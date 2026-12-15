package apikit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
)

const retention = 24 * time.Hour

type Record struct {
	BodyHash  string
	Status    int
	Response  json.RawMessage
	CreatedAt time.Time
}

type Store interface {
	Get(ctx context.Context, caller, key string) (Record, bool, error)
	Put(ctx context.Context, caller, key string, r Record) error
}

type identity struct{ caller, key string }

type MemoryStore struct {
	mu          sync.Mutex
	data        map[identity]Record
	nextCleanup time.Time
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{data: make(map[identity]Record)} }

func (m *MemoryStore) Get(_ context.Context, caller, key string) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := identity{caller, key}
	r, ok := m.data[id]
	if ok && time.Since(r.CreatedAt) >= retention {
		delete(m.data, id)
		return Record{}, false, nil
	}
	r.Response = bytes.Clone(r.Response)
	return r, ok, nil
}

func (m *MemoryStore) Put(_ context.Context, caller, key string, r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if !now.Before(m.nextCleanup) {
		for id, v := range m.data {
			if now.Sub(v.CreatedAt) >= retention {
				delete(m.data, id)
			}
		}
		m.nextCleanup = now.Add(time.Hour)
	}
	r.Response = bytes.Clone(r.Response)
	m.data[identity{caller, key}] = r
	return nil
}

type SQLStore struct {
	db    *sql.DB
	table string
}

var identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func NewSQLStore(db *sql.DB, table string) (*SQLStore, error) {
	if !identifier.MatchString(table) {
		return nil, errors.New("invalid idempotency table name")
	}
	table = `"` + table + `"`
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS ` + table + ` (
 caller TEXT NOT NULL, request_key TEXT NOT NULL, body_hash TEXT NOT NULL,
 status INTEGER NOT NULL, response TEXT NOT NULL, created_at BIGINT NOT NULL,
 PRIMARY KEY (caller,request_key))`)
	if err != nil {
		return nil, err
	}
	return &SQLStore{db, table}, nil
}

func (s *SQLStore) Get(ctx context.Context, caller, key string) (Record, bool, error) {
	var r Record
	var created int64
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body_hash,status,response,created_at FROM `+s.table+` WHERE caller=$1 AND request_key=$2 AND created_at>$3`, caller, key, time.Now().Add(-retention).UnixNano()).Scan(&r.BodyHash, &r.Status, &body, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	r.Response = json.RawMessage(body)
	r.CreatedAt = time.Unix(0, created).UTC()
	return r, true, nil
}

func (s *SQLStore) Put(ctx context.Context, caller, key string, r Record) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO `+s.table+` (caller,request_key,body_hash,status,response,created_at) VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (caller,request_key) DO UPDATE SET body_hash=excluded.body_hash,status=excluded.status,response=excluded.response,created_at=excluded.created_at`,
		caller, key, r.BodyHash, r.Status, string(r.Response), r.CreatedAt.UnixNano())
	return err
}

// A pending row keeps other replicas from starting the same operation.
func (s *SQLStore) reserve(ctx context.Context, caller, key string, r Record) (bool, error) {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM "+s.table+" WHERE created_at <= $1", time.Now().Add(-retention).UnixNano()); err != nil {
		return false, err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO `+s.table+` (caller,request_key,body_hash,status,response,created_at)
 VALUES ($1,$2,$3,0,'',$4) ON CONFLICT (caller,request_key) DO NOTHING`, caller, key, r.BodyHash, r.CreatedAt.UnixNano())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Coordinate concurrent calls without holding a database connection during fn.
var inFlight sync.Map

func acquire(ctx context.Context, id identity) (func(), error) {
	for {
		done := make(chan struct{})
		prev, loaded := inFlight.LoadOrStore(id, done)
		if !loaded {
			return func() { inFlight.Delete(id); close(done) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prev.(chan struct{}):
		}
	}
}

// Do returns the original value on execution and json.RawMessage on replay.
// Only completed, error-free calls are cached.
func Do(ctx context.Context, store Store, caller, key string, body []byte, fn func() (int, any, error)) (int, any, error) {
	if key == "" {
		return fn()
	}
	release, err := acquire(ctx, identity{caller, key})
	if err != nil {
		return 0, nil, err
	}
	defer release()
	r := Record{BodyHash: fmt.Sprintf("%x", sha256.Sum256(body))}
	sqlStore, isSQL := store.(*SQLStore)
	// A replica may have crashed while executing a non-repeatable operation.
	// Bound the wait without silently taking over its reservation.
	waitUntil := time.Now().Add(10 * time.Second)
	for {
		old, ok, err := store.Get(ctx, caller, key)
		if err != nil {
			return 0, nil, err
		}
		if ok {
			if old.BodyHash != r.BodyHash {
				return 409, nil, Err(409, "conflict", "Idempotency key was used with a different request body")
			}
			if old.Status != 0 {
				return old.Status, old.Response, nil
			}
			if time.Now().After(waitUntil) {
				return 503, nil, Err(503, "upstream_unavailable", "The original request is still pending")
			}
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		r.CreatedAt = time.Now().UTC()
		if !isSQL {
			break
		}
		reserved, err := sqlStore.reserve(ctx, caller, key, r)
		if err != nil {
			return 0, nil, err
		}
		if reserved {
			break
		}
	}
	completed := false
	if isSQL {
		defer func() {
			if !completed {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_, _ = sqlStore.db.ExecContext(cleanup, "DELETE FROM "+sqlStore.table+" WHERE caller=$1 AND request_key=$2 AND status=0 AND created_at=$3", caller, key, r.CreatedAt.UnixNano())
			}
		}()
	}
	status, resp, err := fn()
	if err != nil {
		return status, resp, err
	}
	if status < 100 || status > 599 {
		return 0, nil, errors.New("invalid HTTP status for idempotent response")
	}
	r.Status = status
	r.Response, err = json.Marshal(resp)
	if err != nil {
		return 0, nil, err
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err = store.Put(persist, caller, key, r); err != nil {
		return 0, nil, err
	}
	completed = true
	return status, resp, nil
}
