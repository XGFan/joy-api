package apikit

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const retention = 24 * time.Hour

type Record struct {
	BodyHash  string
	Status    int
	Response  json.RawMessage
	CreatedAt time.Time
}

// Store the discriminator separately without changing Record's public layout.
type storedRecord struct {
	Record
	isError bool
}

// Store persists idempotency records. A Store with only Get and Put must
// keep BodyHash as given: failure records carry an "error:" prefix, so it
// can be longer than a 64-character hex digest.
type Store interface {
	Get(ctx context.Context, caller, key string) (Record, bool, error)
	Put(ctx context.Context, caller, key string, r Record) error
}

type identity struct{ caller, key string }

type MemoryStore struct {
	mu          sync.Mutex
	data        map[identity]storedRecord
	nextCleanup time.Time
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{data: make(map[identity]storedRecord)} }

func (m *MemoryStore) Get(ctx context.Context, caller, key string) (Record, bool, error) {
	r, ok, err := m.read(ctx, caller, key)
	return r.Record, ok, err
}

func (m *MemoryStore) read(ctx context.Context, caller, key string) (storedRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return storedRecord{}, false, err
	}
	id := identity{caller, key}
	r, ok := m.data[id]
	if ok && time.Since(r.CreatedAt) >= retention {
		delete(m.data, id)
		return storedRecord{}, false, nil
	}
	r.Response = bytes.Clone(r.Response)
	return r, ok, nil
}

func (m *MemoryStore) Put(_ context.Context, caller, key string, r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanup()
	r.Response = bytes.Clone(r.Response)
	m.data[identity{caller, key}] = storedRecord{Record: r}
	return nil
}

func (m *MemoryStore) cleanup() {
	now := time.Now()
	if !now.Before(m.nextCleanup) {
		for id, v := range m.data {
			if now.Sub(v.CreatedAt) >= retention {
				delete(m.data, id)
			}
		}
		m.nextCleanup = now.Add(time.Hour)
	}
}

type SQLStore struct {
	db          *sql.DB
	table       string
	nextCleanup atomic.Int64
}

var identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func NewSQLStore(db *sql.DB, table string) (*SQLStore, error) {
	if !identifier.MatchString(table) {
		return nil, errors.New("invalid idempotency table name")
	}
	index := `"` + table + `_created_at"`
	table = `"` + table + `"`
	// PostgreSQL's IF NOT EXISTS can still fail when replicas start together;
	// the retry then finds the object created by the other one.
	ddl := func(query string) error {
		_, err := db.Exec(query)
		if err != nil {
			_, err = db.Exec(query)
		}
		return err
	}
	err := ddl(`CREATE TABLE IF NOT EXISTS ` + table + ` (
 caller TEXT NOT NULL, request_key TEXT NOT NULL, body_hash TEXT NOT NULL,
 status INTEGER NOT NULL, response TEXT NOT NULL, created_at BIGINT NOT NULL,
 is_error BOOLEAN NOT NULL DEFAULT FALSE,
 PRIMARY KEY (caller,request_key))`)
	if err != nil {
		return nil, err
	}
	// SQLite does not support ADD COLUMN IF NOT EXISTS. Recheck on
	// failure in case another replica migrated the same table concurrently.
	// Probe the column itself: a "SELECT *" plan cached by a PostgreSQL
	// driver fails once another replica changes the column list.
	hasMarker := func() bool {
		rows, err := db.Query("SELECT is_error FROM " + table + " WHERE 1=0")
		if err != nil {
			return false
		}
		return rows.Close() == nil
	}
	if !hasMarker() {
		if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN is_error BOOLEAN NOT NULL DEFAULT FALSE"); err != nil && !hasMarker() {
			return nil, err
		}
	}
	if err = ddl("CREATE INDEX IF NOT EXISTS " + index + " ON " + table + " (created_at)"); err != nil {
		return nil, err
	}
	return &SQLStore{db: db, table: table}, nil
}

func (s *SQLStore) Get(ctx context.Context, caller, key string) (Record, bool, error) {
	r, ok, err := s.read(ctx, caller, key)
	return r.Record, ok, err
}

func (s *SQLStore) read(ctx context.Context, caller, key string) (storedRecord, bool, error) {
	var r storedRecord
	var created int64
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body_hash,status,response,created_at,is_error FROM `+s.table+` WHERE caller=$1 AND request_key=$2 AND created_at>$3`, caller, key, time.Now().Add(-retention).UnixNano()).Scan(&r.BodyHash, &r.Status, &body, &created, &r.isError)
	if errors.Is(err, sql.ErrNoRows) {
		return storedRecord{}, false, nil
	}
	if err != nil {
		return storedRecord{}, false, err
	}
	r.Response = json.RawMessage(body)
	r.CreatedAt = time.Unix(0, created).UTC()
	return r, true, nil
}

func (s *SQLStore) Put(ctx context.Context, caller, key string, r Record) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO `+s.table+` (caller,request_key,body_hash,status,response,created_at) VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (caller,request_key) DO UPDATE SET is_error=FALSE,body_hash=excluded.body_hash,status=excluded.status,response=excluded.response,created_at=excluded.created_at`,
		caller, key, r.BodyHash, r.Status, string(r.Response), r.CreatedAt.UnixNano())
	return err
}

// Pending records use the response column for an opaque ownership token.
// Each reservation expires after 24 hours. Completion restarts the clock.
type reservations interface {
	read(context.Context, string, string) (storedRecord, bool, error)
	reserve(context.Context, string, string, Record) (bool, error)
	finish(context.Context, string, string, Record, *storedRecord) error
}

var lostReservation = errors.New("idempotency reservation lost")

func (m *MemoryStore) reserve(ctx context.Context, caller, key string, r Record) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanup()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	id := identity{caller, key}
	if old, ok := m.data[id]; ok && time.Since(old.CreatedAt) < retention {
		return false, nil
	}
	m.data[id] = storedRecord{Record: r}
	return true, nil
}

func (m *MemoryStore) finish(_ context.Context, caller, key string, owner Record, r *storedRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := identity{caller, key}
	if old, ok := m.data[id]; !ok || old.Status != 0 || !old.CreatedAt.Equal(owner.CreatedAt) || !bytes.Equal(old.Response, owner.Response) {
		return lostReservation
	}
	if r == nil {
		delete(m.data, id)
	} else {
		m.data[id] = *r
	}
	return nil
}

func (s *SQLStore) reserve(ctx context.Context, caller, key string, r Record) (bool, error) {
	now := time.Now()
	cutoff := now.Add(-retention).UnixNano()
	if next := s.nextCleanup.Load(); next <= now.UnixNano() && s.nextCleanup.CompareAndSwap(next, now.Add(time.Minute).UnixNano()) {
		_, err := s.db.ExecContext(ctx, `DELETE FROM `+s.table+` WHERE created_at<=$1 AND (caller,request_key) IN
 (SELECT caller,request_key FROM `+s.table+` WHERE created_at<=$1 ORDER BY created_at LIMIT 500)`, cutoff)
		if err != nil {
			return false, err
		}
	}
	// Keep cancellation during the insert from leaving an autocommitted
	// reservation. Once Commit succeeds the caller must execute the operation.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO `+s.table+` (caller,request_key,body_hash,status,response,created_at)
 VALUES ($1,$2,$3,0,$4,$5) ON CONFLICT (caller,request_key) DO UPDATE SET
 is_error=FALSE,body_hash=excluded.body_hash,status=0,response=excluded.response,created_at=excluded.created_at
 WHERE `+s.table+`.created_at<=$6`, caller, key, r.BodyHash, string(r.Response), r.CreatedAt.UnixNano(), cutoff)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *SQLStore) finish(ctx context.Context, caller, key string, owner Record, r *storedRecord) error {
	const condition = " WHERE caller=$1 AND request_key=$2 AND status=0 AND response=$3 AND created_at=$4"
	args := []any{caller, key, string(owner.Response), owner.CreatedAt.UnixNano()}
	query := "DELETE FROM " + s.table + condition
	if r != nil {
		query = "UPDATE " + s.table + " SET status=$5,response=$6,created_at=$7,is_error=$8" + condition
		args = append(args, r.Status, string(r.Response), r.CreatedAt.UnixNano(), r.isError)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return lostReservation
	}
	return err
}

type flightKey struct {
	store any
	identity
}
type flight struct {
	hash string
	done chan struct{}
}

var inFlight sync.Map

func pending() *Error { return &Error{409, "conflict", "The original request is still processing"} }
func mismatch() *Error {
	return &Error{409, "conflict", "Idempotency key was used with a different request body"}
}

// Only stores with atomic reservations can safely have independent gates.
// Different Get/Put wrappers may refer to the same backing data.
func acquire(ctx context.Context, store Store, id identity, hash string) (func(), error) {
	k := flightKey{identity: id}
	switch store.(type) {
	case *MemoryStore, *SQLStore:
		k.store = store
	}
	f := flight{hash, make(chan struct{})}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		prior, busy := inFlight.LoadOrStore(k, f)
		if !busy {
			return func() { inFlight.Delete(k); close(f.done) }, nil
		}
		if k.store != nil && prior.(flight).hash != hash {
			return nil, mismatch()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prior.(flight).done:
		}
	}
}

// Get/Put-only stores cannot persist an extra field. Their generated hashes
// are always hex, so this tag cannot collide with a legacy business response.
const errorHashPrefix = "error:"

func readRecord(ctx context.Context, store Store, caller, key string) (storedRecord, bool, error) {
	if rs, ok := store.(reservations); ok {
		return rs.read(ctx, caller, key)
	}
	r, ok, err := store.Get(ctx, caller, key)
	var marked bool
	r.BodyHash, marked = strings.CutPrefix(r.BodyHash, errorHashPrefix)
	return storedRecord{r, marked}, ok, err
}

var errWaitLimit = errors.New("idempotency wait limit reached")

// Only our own wait limit means "still processing"; a caller's earlier
// deadline or cancellation is returned as is.
func waitFailure(ctx context.Context, err error) (int, any, error) {
	if errors.Is(context.Cause(ctx), errWaitLimit) {
		return 409, nil, pending()
	}
	if e, ok := err.(*Error); ok {
		return e.Status, nil, e
	}
	return 0, nil, err
}

// Run and serialize inside the same recovery boundary. A broken response
// encoder cannot make a completed side effect safe to repeat.
// A rejection (4xx) also returns fn's own error, so wrappers such as
// huma.ErrorWithHeaders keep their headers on the way out.
func execute(ctx context.Context, fn func() (int, any, error)) (status int, resp any, failure *Error, raw []byte, rejection error) {
	defer func() {
		if v := recover(); v != nil {
			slog.ErrorContext(ctx, "apikit: operation panicked", "panic", v, "stack", string(debug.Stack()))
			status, resp, failure, raw, rejection = 500, nil, internalError(), nil, nil
		}
	}()
	status, resp, err := fn()
	if err != nil {
		if !isStatusError(err) {
			slog.ErrorContext(ctx, "apikit: operation failed", "err", err)
		}
		failure = normalize(err)
		if failure.Status >= 400 && failure.Status <= 499 {
			return failure.Status, nil, failure, nil, err
		}
		if failure.Status >= 500 && failure.Status <= 599 {
			return failure.Status, nil, failure, nil, nil
		}
		return 500, nil, internalError(), nil, nil
	}
	if status >= 100 && status <= 599 {
		if raw, err = json.Marshal(resp); err == nil {
			return status, resp, nil, raw, nil
		}
		slog.ErrorContext(ctx, "apikit: cannot encode response", "err", err)
	}
	return 500, nil, internalError(), nil, nil
}

// Do returns the original value on execution and json.RawMessage on replay.
// Only rejected requests (4xx StatusErrors) release their key for a retry.
func Do(ctx context.Context, store Store, caller, key string, body []byte, fn func() (int, any, error)) (int, any, error) {
	if key == "" {
		return unkeyed(ctx, fn)
	}
	wait, cancelWait := context.WithTimeoutCause(ctx, 10*time.Second, errWaitLimit)
	defer cancelWait()
	owner := Record{BodyHash: fmt.Sprintf("%x", sha256.Sum256(body))}
	release, err := acquire(wait, store, identity{caller, key}, owner.BodyHash)
	if err != nil {
		return waitFailure(wait, err)
	}
	defer release()
	rs, _ := store.(reservations)
	for {
		old, ok, err := readRecord(wait, store, caller, key)
		if err != nil {
			return waitFailure(wait, err)
		}
		if err := wait.Err(); err != nil {
			return waitFailure(wait, err)
		}
		if ok {
			if old.BodyHash != owner.BodyHash {
				return 409, nil, mismatch()
			}
			if old.Status != 0 {
				if old.isError {
					e := &Error{Status: old.Status}
					if err := json.Unmarshal(old.Response, e); err != nil {
						return 500, nil, internalError()
					}
					return old.Status, nil, e
				}
				return old.Status, old.Response, nil
			}
			select {
			case <-wait.Done():
				return waitFailure(wait, wait.Err())
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		if rs == nil {
			break
		}
		owner.CreatedAt = time.Now().UTC()
		owner.Response, _ = json.Marshal(rand.Text())
		reserved, err := rs.reserve(wait, caller, key, owner)
		// A successful reservation wins the deadline race. Always run and
		// finalize it, using a separate persistence context below.
		if reserved {
			break
		}
		if err != nil {
			return waitFailure(wait, err)
		}
	}
	cancelWait()

	status, resp, failure, raw, rejection := execute(ctx, fn)
	var result *storedRecord
	if failure == nil || status >= 500 {
		if failure != nil {
			raw, _ = json.Marshal(failure)
		}
		result = &storedRecord{Record{owner.BodyHash, status, raw, time.Now().UTC()}, failure != nil}
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if rs != nil {
		err = rs.finish(persist, caller, key, owner, result)
	} else if result != nil {
		if result.isError {
			result.BodyHash = errorHashPrefix + result.BodyHash
		}
		err = store.Put(persist, caller, key, result.Record)
	}
	if err != nil {
		return 0, nil, err
	}
	if rejection != nil {
		return status, nil, rejection
	}
	if failure != nil {
		return status, nil, failure
	}
	return status, resp, nil
}

func unkeyed(ctx context.Context, fn func() (int, any, error)) (status int, resp any, err error) {
	defer func() {
		if v := recover(); v != nil {
			slog.ErrorContext(ctx, "apikit: operation panicked", "panic", v, "stack", string(debug.Stack()))
			status, resp, err = 500, nil, internalError()
		}
	}()
	return fn()
}
