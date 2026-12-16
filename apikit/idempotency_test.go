package apikit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errStore = errors.New("store unavailable")

// brokenReservations fails the next reserve or finish once its flag is set.
type brokenReservations struct {
	Store
	reservations
	failReserve, failFinish *atomic.Bool
}

func (s brokenReservations) reserve(ctx context.Context, caller, key string, r Record) (bool, error) {
	if s.failReserve.CompareAndSwap(true, false) {
		return false, errStore
	}
	return s.reservations.reserve(ctx, caller, key, r)
}

func (s brokenReservations) finish(ctx context.Context, caller, key string, owner Record, r *storedRecord) error {
	if s.failFinish.CompareAndSwap(true, false) {
		return errStore
	}
	return s.reservations.finish(ctx, caller, key, owner, r)
}

// brokenPut fails the next pending or final Put once its flag is set.
type brokenPut struct {
	Store
	failReserve, failFinish *atomic.Bool
}

func (s brokenPut) Put(ctx context.Context, caller, key string, r Record) error {
	flag := s.failFinish
	if r.Status == 0 {
		flag = s.failReserve
	}
	if flag.CompareAndSwap(true, false) {
		return errStore
	}
	return s.Store.Put(ctx, caller, key, r)
}

// mapStore is a Get/Put store that never expires records itself.
type mapStore struct {
	mu   sync.Mutex
	data map[identity]Record
}

func (m *mapStore) Get(_ context.Context, caller, key string) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.data[identity{caller, key}]
	return r, ok, nil
}

func (m *mapStore) Put(_ context.Context, caller, key string, r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[identity{caller, key}] = r
	return nil
}

// sqliteDB uses WAL like the services do. With the default rollback journal,
// a write occasionally hits SQLITE_BUSY after Do's wait limit expired, even
// on a single connection (also seen in TestPendingExpiry before DoTx).
func sqliteDB(t *testing.T, conns int, pragmas ...string) *sql.DB {
	pragmas = append([]string{"journal_mode(WAL)"}, pragmas...)
	dsn := "file:" + filepath.Join(t.TempDir(), "idempotency.db")
	for i, p := range pragmas {
		dsn += map[bool]string{true: "?", false: "&"}[i == 0] + "_pragma=" + p
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(conns)
	return db
}

func brokenStore(t *testing.T, kind string, failReserve, failFinish *atomic.Bool) Store {
	switch kind {
	case "memory":
		m := NewMemoryStore()
		return brokenReservations{m, m, failReserve, failFinish}
	case "sql":
		s, err := NewSQLStore(sqliteDB(t, 1), "attempts")
		if err != nil {
			t.Fatal(err)
		}
		return brokenReservations{s, s, failReserve, failFinish}
	}
	return brokenPut{&mapStore{data: map[identity]Record{}}, failReserve, failFinish}
}

func TestReceiptFailure(t *testing.T) {
	for _, kind := range []string{"memory", "sql", "plain"} {
		for _, outcome := range []string{"success", "5xx"} {
			t.Run(kind+"/"+outcome, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var failReserve, failFinish atomic.Bool
					store := brokenStore(t, kind, &failReserve, &failFinish)
					ctx := t.Context()
					calls := 0
					fn := func() (int, any, error) {
						calls++
						if outcome == "5xx" {
							return 0, nil, Err(503, "busy", "Try later")
						}
						return 201, "ok", nil
					}
					failFinish.Store(true)
					if _, _, err := Do(ctx, store, "a", "k", nil, fn); !errors.Is(err, errStore) || calls != 1 {
						t.Fatal(err, calls)
					}
					// The operation may have run: keep refusing until the reservation expires.
					status, _, err := Do(ctx, store, "a", "k", nil, fn)
					if status != 409 || err == nil || !strings.Contains(err.Error(), "processing") || calls != 1 {
						t.Fatal(status, err, calls)
					}
					time.Sleep(24 * time.Hour)
					want := 201
					if outcome == "5xx" {
						want = 503
					}
					if status, _, _ := Do(ctx, store, "a", "k", nil, fn); status != want || calls != 2 {
						t.Fatal(status, calls)
					}
				})
			})
		}
		t.Run(kind+"/reserve", func(t *testing.T) {
			var failReserve, failFinish atomic.Bool
			store := brokenStore(t, kind, &failReserve, &failFinish)
			calls := 0
			fn := func() (int, any, error) { calls++; return 201, "ok", nil }
			failReserve.Store(true)
			if _, _, err := Do(t.Context(), store, "a", "k", nil, fn); !errors.Is(err, errStore) || calls != 0 {
				t.Fatal(err, calls)
			}
			if status, _, err := Do(t.Context(), store, "a", "k", nil, fn); status != 201 || err != nil || calls != 1 {
				t.Fatal(status, err, calls)
			}
		})
	}
}

func txStore(t *testing.T, conns int, pragmas ...string) (*sql.DB, *SQLStore) {
	db := sqliteDB(t, conns, pragmas...)
	if _, err := db.Exec("CREATE TABLE things (name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	store, err := NewSQLStore(db, "receipts")
	if err != nil {
		t.Fatal(err)
	}
	return db, store
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insertThing(tx *sql.Tx, name string) error {
	_, err := tx.Exec("INSERT INTO things (name) VALUES ($1)", name)
	return err
}

func TestDoTx(t *testing.T) {
	ctx := t.Context()
	t.Run("commit and replay", func(t *testing.T) {
		db, store := txStore(t, 1)
		calls := 0
		fn := func(tx *sql.Tx) (int, any, error) {
			calls++
			return 201, "created", insertThing(tx, "a")
		}
		status, resp, err := DoTx(ctx, store, "a", "k", nil, fn)
		if status != 201 || err != nil || resp != "created" {
			t.Fatal(status, resp, err)
		}
		status, resp, err = DoTx(ctx, store, "a", "k", nil, fn)
		if raw, ok := resp.(json.RawMessage); status != 201 || err != nil || !ok || string(raw) != `"created"` || calls != 1 {
			t.Fatal(status, resp, err, calls)
		}
		if status, _, _ := DoTx(ctx, store, "a", "k", []byte("other"), fn); status != 409 {
			t.Fatal(status)
		}
		if n := count(t, db, "SELECT count(*) FROM things"); n != 1 {
			t.Fatal(n)
		}
	})
	t.Run("failures roll back", func(t *testing.T) {
		db, store := txStore(t, 1)
		rejection := Err(422, "invalid_request", "Bad input")
		for key, tc := range map[string]struct {
			fn     func() (int, any, error)
			status int
		}{
			"5xx":       {func() (int, any, error) { return 0, nil, Err(503, "busy", "Try later") }, 503},
			"plain":     {func() (int, any, error) { return 0, nil, errors.New("private") }, 500},
			"panic":     {func() (int, any, error) { panic("private") }, 500},
			"marshal":   {func() (int, any, error) { return 201, make(chan int), nil }, 500},
			"rejection": {func() (int, any, error) { return 0, nil, rejection }, 422},
		} {
			status, _, err := DoTx(ctx, store, "a", key, nil, func(tx *sql.Tx) (int, any, error) {
				if err := insertThing(tx, key); err != nil {
					t.Fatal(err)
				}
				return tc.fn()
			})
			if status != tc.status || err == nil || (key == "rejection" && !errors.Is(err, rejection)) {
				t.Fatal(key, status, err)
			}
			if n := count(t, db, "SELECT count(*) FROM things WHERE name=$1", key); n != 0 {
				t.Fatal(key, "business write kept")
			}
			if n := count(t, db, "SELECT count(*) FROM receipts WHERE request_key=$1", key); n != 0 {
				t.Fatal(key, "failure stored")
			}
			// Nothing happened, so the same key runs again.
			if status, _, err := DoTx(ctx, store, "a", key, nil, func(tx *sql.Tx) (int, any, error) { return 201, "ok", insertThing(tx, key) }); status != 201 || err != nil {
				t.Fatal(key, status, err)
			}
		}
	})
	t.Run("save and commit failures roll back", func(t *testing.T) {
		db, store := txStore(t, 1, "foreign_keys(1)")
		_, err := db.Exec(`CREATE TRIGGER deny BEFORE INSERT ON receipts WHEN NEW.request_key='denied' BEGIN SELECT RAISE(ABORT, 'denied'); END;
 CREATE TABLE parents (id INTEGER PRIMARY KEY);
 CREATE TABLE children (parent INTEGER REFERENCES parents(id) DEFERRABLE INITIALLY DEFERRED)`)
		if err != nil {
			t.Fatal(err)
		}
		cases := map[string]func(tx *sql.Tx) error{
			// The receipt insert fails after fn succeeded.
			"denied": func(tx *sql.Tx) error { return insertThing(tx, "denied") },
			// A deferred foreign key fails only at COMMIT.
			"orphan": func(tx *sql.Tx) error {
				if err := insertThing(tx, "orphan"); err != nil {
					return err
				}
				_, err := tx.Exec("INSERT INTO children (parent) VALUES (1)")
				return err
			},
		}
		for key, write := range cases {
			status, resp, err := DoTx(ctx, store, "a", key, nil, func(tx *sql.Tx) (int, any, error) { return 201, "ok", write(tx) })
			if status != 0 || resp != nil || err == nil {
				t.Fatal(key, status, resp, err)
			}
			if n := count(t, db, "SELECT count(*) FROM things") + count(t, db, "SELECT count(*) FROM children") + count(t, db, "SELECT count(*) FROM receipts"); n != 0 {
				t.Fatal(key, "partial commit", n)
			}
		}
		// The single connection is still usable after a failed COMMIT.
		if status, _, err := DoTx(ctx, store, "a", "after", nil, func(tx *sql.Tx) (int, any, error) { return 201, "ok", insertThing(tx, "after") }); status != 201 || err != nil {
			t.Fatal(status, err)
		}
		if n := count(t, db, "SELECT count(*) FROM things"); n != 1 {
			t.Fatal(n)
		}
	})
	t.Run("concurrent same key", func(t *testing.T) {
		db, store := txStore(t, 1)
		var calls atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				status, _, err := DoTx(ctx, store, "a", "same", nil, func(tx *sql.Tx) (int, any, error) {
					calls.Add(1)
					return 201, "ok", insertThing(tx, "same")
				})
				if status != 201 || err != nil {
					t.Error(status, err)
				}
			})
		}
		wg.Wait()
		if calls.Load() != 1 || count(t, db, "SELECT count(*) FROM things") != 1 {
			t.Fatal(calls.Load())
		}
	})
	t.Run("unkeyed", func(t *testing.T) {
		db, store := txStore(t, 1)
		boom := errors.New("boom")
		if _, _, err := DoTx(ctx, store, "a", "", nil, func(tx *sql.Tx) (int, any, error) { insertThing(tx, "x"); return 0, nil, boom }); !errors.Is(err, boom) {
			t.Fatal(err)
		}
		if _, _, err := DoTx(ctx, store, "a", "", nil, func(tx *sql.Tx) (int, any, error) { return 201, nil, insertThing(tx, "y") }); err != nil {
			t.Fatal(err)
		}
		if n := count(t, db, "SELECT count(*) FROM things"); n != 1 {
			t.Fatal(n)
		}
		if n := count(t, db, "SELECT count(*) FROM receipts"); n != 0 {
			t.Fatal(n)
		}
	})
	t.Run("lost race replays", func(t *testing.T) {
		db, store := txStore(t, 2)
		// A second store on the same table stands in for another process.
		other, err := NewSQLStore(db, "receipts")
		if err != nil {
			t.Fatal(err)
		}
		status, resp, err := DoTx(ctx, store, "a", "race", nil, func(tx *sql.Tx) (int, any, error) {
			theirs := Record{BodyHash: fmt.Sprintf("%x", sha256.Sum256(nil)), Status: 200, Response: json.RawMessage(`"theirs"`), CreatedAt: time.Now().UTC()}
			if err := other.Put(ctx, "a", "race", theirs); err != nil {
				t.Fatal(err)
			}
			return 201, "mine", insertThing(tx, "mine")
		})
		if raw, ok := resp.(json.RawMessage); status != 200 || err != nil || !ok || string(raw) != `"theirs"` {
			t.Fatal(status, resp, err)
		}
		if n := count(t, db, "SELECT count(*) FROM things"); n != 0 {
			t.Fatal("loser committed", n)
		}
	})
	t.Run("shared table", func(t *testing.T) {
		db, store := txStore(t, 1)
		other, err := NewSQLStore(db, "receipts")
		if err != nil {
			t.Fatal(err)
		}
		type outcome struct {
			status int
			resp   any
			err    error
		}
		// Each side starts first once and blocks; the other must replay its result.
		for _, txFirst := range []bool{false, true} {
			key := fmt.Sprint("mixed-", txFirst)
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan outcome, 1)
			var secondCalls atomic.Int32
			first := func() (int, any, error) { close(started); <-release; return 201, "first", nil }
			go func() {
				if txFirst {
					DoTx(ctx, store, "a", key, nil, func(tx *sql.Tx) (int, any, error) { return first() })
				} else {
					Do(ctx, other, "a", key, nil, first)
				}
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal(txFirst, "first request did not start")
			}
			go func() {
				var o outcome
				if txFirst {
					o.status, o.resp, o.err = Do(ctx, other, "a", key, nil, func() (int, any, error) { secondCalls.Add(1); return 202, "second", nil })
				} else {
					o.status, o.resp, o.err = DoTx(ctx, store, "a", key, nil, func(*sql.Tx) (int, any, error) { secondCalls.Add(1); return 202, "second", nil })
				}
				done <- o
			}()
			time.Sleep(300 * time.Millisecond)
			close(release)
			select {
			case o := <-done:
				if raw, ok := o.resp.(json.RawMessage); o.status != 201 || o.err != nil || !ok || string(raw) != `"first"` || secondCalls.Load() != 0 {
					t.Fatal(txFirst, o, secondCalls.Load())
				}
			case <-time.After(5 * time.Second):
				t.Fatal(txFirst, "second request did not finish")
			}
		}
		if n := count(t, db, "SELECT count(*) FROM receipts WHERE status=0"); n != 0 {
			t.Fatal("pending left", n)
		}
	})
}
