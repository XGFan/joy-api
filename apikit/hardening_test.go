package apikit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type externalStatus int

func (e externalStatus) ContentType(string) string { return "text/plain" }
func (e externalStatus) Error() string             { return "External error" }
func (e externalStatus) GetStatus() int            { return int(e) }

func TestErrorBoundary(t *testing.T) {
	keys, _ := ParseClientKeys("demo:sample")
	api, h := NewProgramAPI(Options{Keys: keys})
	type input struct {
		N int `query:"n"`
	}
	type output struct{ Body float64 }
	huma.Get(api, "/v1/check", func(ctx context.Context, in *input) (*output, error) {
		if in.N == 1 {
			return nil, externalStatus(503)
		}
		return &output{Body: math.NaN()}, nil
	})
	for query, status := range map[string]int{"bad": 422, "1": 503, "2": 500} {
		w := request(h, "GET", "/v1/check?n="+query, "Bearer sample")
		var body map[string]string
		if w.Code != status || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body) != 2 || body["error"] != errorCode(status) || body["message"] == "" {
			t.Errorf("%s: %d %v %s", query, w.Code, w.Header(), w.Body.String())
		}
	}
}

func TestStrictCursorAndRetry(t *testing.T) {
	var dest struct{ ID int }
	for _, v := range []any{nil, map[string]int{"ID": 1, "extra": 2}} {
		if DecodeCursor(EncodeCursor(v), &dest) == nil {
			t.Fatal(v)
		}
	}
	if NewAccepted("id", JobQueued, "/job", -2).RetryAfter != 0 {
		t.Fatal("negative retry")
	}
}

func TestIdempotentFailures(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "idempotency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	sqlStore, err := NewSQLStore(db, "attempts")
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]Store{"memory": NewMemoryStore(), "sql": sqlStore, "plain": plainStore{NewMemoryStore()}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			for key, tc := range map[string]struct {
				err  error
				want Error
			}{
				"custom":   {Err(502, "custom", "Retry later"), Error{502, "custom", "Retry later"}},
				"external": {externalStatus(503), Error{503, "upstream_unavailable", "External error"}},
				"plain":    {errors.New("private"), *internalError()},
				"panic":    {nil, *internalError()},
				"marshal":  {nil, *internalError()},
			} {
				calls := 0
				for range 2 {
					status, _, err := Do(ctx, store, "a", key, nil, func() (int, any, error) {
						calls++
						if key == "panic" {
							panic("private")
						}
						if key == "marshal" {
							return 201, make(chan int), nil
						}
						return 0, nil, tc.err
					})
					if e, ok := err.(*Error); !ok || *e != tc.want || status != tc.want.Status || calls != 1 {
						t.Fatalf("%s: %d %v %d", key, status, err, calls)
					}
				}
				if status, _, _ := Do(ctx, store, "a", key, []byte("changed"), nil); status != 409 {
					t.Error(status)
				}
			}
			for i, rejection := range []error{Err(422, "invalid_request", "Bad input"), externalStatus(422)} {
				key := strconv.Itoa(i)
				status, _, err := Do(ctx, store, "b", key, nil, func() (int, any, error) { return 0, nil, rejection })
				if status != 422 || err == nil {
					t.Fatal(status, err)
				}
				status, _, err = Do(ctx, store, "b", key, []byte("fixed"), func() (int, any, error) { return 201, "ok", nil })
				if status != 201 || err != nil {
					t.Fatal(status, err)
				}
			}
			// A rejection keeps the caller's own error, headers included.
			busy := huma.ErrorWithHeaders(Err(429, "rate_limited", "Busy"), http.Header{"Retry-After": {"2"}})
			status, _, err := Do(ctx, store, "c", "busy", nil, func() (int, any, error) { return 0, nil, busy })
			var he huma.HeadersError
			if status != 429 || !errors.Is(err, busy) || !errors.As(err, &he) || he.GetHeaders().Get("Retry-After") != "2" {
				t.Fatal(status, err)
			}
		})
	}
}

func TestPendingExpiry(t *testing.T) {
	for _, name := range []string{"memory", "sql"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var store Store = NewMemoryStore()
				if name == "sql" {
					db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "idempotency.db"))
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					db.SetMaxOpenConns(1)
					store, err = NewSQLStore(db, "attempts")
					if err != nil {
						t.Fatal(err)
					}
				}
				ctx := t.Context()
				rs := store.(reservations)
				old := Record{BodyHash: fmt.Sprintf("%x", sha256.Sum256(nil)), Response: json.RawMessage(`"old"`), CreatedAt: time.Now().UTC()}
				if err := store.Put(ctx, "a", "pending", old); err != nil {
					t.Fatal(err)
				}
				time.Sleep(23 * time.Hour)
				status, _, err := Do(ctx, store, "a", "pending", nil, nil)
				if status != 409 || err == nil || !strings.Contains(err.Error(), "processing") {
					t.Fatal(status, err)
				}
				// Run cleanup just before expiry so the next reservation must replace
				// the expired record even when the next cleanup batch is not due.
				time.Sleep(time.Until(old.CreatedAt.Add(24*time.Hour - time.Second)))
				if ok, err := rs.reserve(ctx, "a", "pending", Record{CreatedAt: time.Now()}); err != nil || ok {
					t.Fatal("live reservation replaced", err)
				}
				time.Sleep(time.Second)
				status, body, err := Do(ctx, store, "a", "pending", []byte("new body"), func() (int, any, error) {
					for _, r := range []*storedRecord{nil, {Record: Record{Status: 200, CreatedAt: time.Now()}}} {
						if !errors.Is(rs.finish(ctx, "a", "pending", old, r), lostReservation) {
							t.Error("stale owner")
						}
					}
					time.Sleep(time.Hour)
					return 201, "new", nil
				})
				if status != 201 || err != nil || body != "new" {
					t.Fatal(status, body, err)
				}
				time.Sleep(23 * time.Hour)
				if got, ok, err := store.Get(ctx, "a", "pending"); err != nil || !ok || string(got.Response) != `"new"` {
					t.Fatal(got, ok, err)
				}
				time.Sleep(time.Hour)
				if _, ok, err := store.Get(ctx, "a", "pending"); err != nil || ok {
					t.Fatal("completed record still visible", err)
				}
			})
		})
	}
}

func TestFlightLimitAndIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := NewMemoryStore(), NewMemoryStore()
		started, release := make(chan struct{}), make(chan struct{})
		go func() {
			status, _, err := Do(t.Context(), a, "a", "key", nil, func() (int, any, error) {
				close(started)
				<-release
				return 201, "ok", nil
			})
			if status != 201 || err != nil {
				t.Error(status, err)
			}
		}()
		<-started
		defer close(release)
		status, _, err := Do(t.Context(), b, "a", "key", nil, func() (int, any, error) { return 202, "other", nil })
		if status != 202 || err != nil {
			t.Fatal(status, err)
		}
		start := time.Now()
		status, _, err = Do(t.Context(), a, "a", "key", nil, nil)
		if status != 409 || err == nil || !strings.Contains(err.Error(), "processing") || time.Since(start) != 10*time.Second {
			t.Fatal(status, err, time.Since(start))
		}
	})
}

func TestSQLCleanup(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "idempotency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := NewSQLStore(db, "records")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<501)
 INSERT INTO records (caller,request_key,body_hash,status,response,created_at) SELECT 'a',n,'',200,'null',0 FROM ids`)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := store.Put(ctx, "a", "pending", Record{CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, "a", "expired", Record{CreatedAt: time.Unix(-1, 0)}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"first", "second"} {
		if _, _, err := Do(ctx, store, "a", key, nil, func() (int, any, error) { return 200, "ok", nil }); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := db.QueryRow("SELECT count(*) FROM records WHERE created_at<=0").Scan(&left); err != nil || left != 2 {
			t.Fatal(left, err)
		}
	}
	var expired int
	if err := db.QueryRow("SELECT count(*) FROM records WHERE request_key='expired'").Scan(&expired); err != nil || expired != 0 {
		t.Fatal(expired, err)
	}
	if _, ok, err := store.Get(ctx, "a", "pending"); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

type slowWriter struct {
	*httptest.ResponseRecorder
	started, unblock chan struct{}
}

func (w slowWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.unblock
	return len(p), nil
}

func TestSlowSpecClient(t *testing.T) {
	h := program(t, "", io.Discard, false)
	w := slowWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	defer close(w.unblock)
	go h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	<-w.started
	done := make(chan int, 1)
	go func() { done <- request(h, "GET", "/openapi.json", "").Code }()
	select {
	case status := <-done:
		if status != 200 {
			t.Fatal(status)
		}
	case <-time.After(time.Second):
		t.Fatal("spec lock held during write")
	}
}

func TestSharedMuxConcurrentSpec(t *testing.T) {
	mux := http.NewServeMux()
	api, handler := NewProgramAPI(Options{Mux: mux})
	huma.Get(api, "/v1/test", func(context.Context, *struct{}) (*testOutput, error) { return &testOutput{}, nil })
	api.OpenAPI().Info.Description = "Registered before first request"
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			<-start
			var h http.Handler = mux
			if i%2 == 0 {
				h = handler
			}
			w := request(h, "GET", "/openapi.json", "")
			if w.Code != 200 || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), "/v1/test") || !strings.Contains(w.Body.String(), "Registered before first request") {
				t.Errorf("bad spec: %d %s", w.Code, w.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()
	for _, path := range []string{"/openapi.yaml", "/openapi-3.0.json", "/openapi-3.0.yaml"} {
		if w := request(mux, "GET", path, ""); w.Code != 404 {
			t.Error(path, w.Code)
		}
	}
}

type plainStore struct{ Store }

func TestBusinessResponseReplay(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "idempotency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE legacy (
 caller TEXT NOT NULL, request_key TEXT NOT NULL, body_hash TEXT NOT NULL,
 status INTEGER NOT NULL, response TEXT NOT NULL, created_at BIGINT NOT NULL,
 PRIMARY KEY (caller,request_key))`)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"error":"business","message":"payload","value":42}`
	_, err = db.Exec("INSERT INTO legacy VALUES ('a','legacy',$1,500,$2,$3)", fmt.Sprintf("%x", sha256.Sum256(nil)), body, time.Now().UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	sqlStore, err := NewSQLStore(db, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	status, got, err := Do(t.Context(), sqlStore, "a", "legacy", nil, nil)
	if status != 500 || err != nil || string(got.(json.RawMessage)) != body {
		t.Fatal(status, got, err)
	}
	for name, store := range map[string]Store{"memory": NewMemoryStore(), "sql": sqlStore, "plain": plainStore{NewMemoryStore()}} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			for i := range 2 {
				status, got, err := Do(t.Context(), store, "a", "business", nil, func() (int, any, error) {
					calls++
					return 500, map[string]any{"error": "business", "message": "payload", "value": 42}, nil
				})
				b, _ := json.Marshal(got)
				_, replayed := got.(json.RawMessage)
				if status != 500 || err != nil || string(b) != body || calls != 1 || replayed != (i == 1) {
					t.Fatal(status, got, err, calls)
				}
			}
		})
	}
}

func TestSharedCustomStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := NewMemoryStore()
		a, b := &plainStore{backend}, &plainStore{backend}
		entered, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		run := func(store Store) {
			status, _, err := Do(t.Context(), store, "a", "shared", nil, func() (int, any, error) {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
				}
				return 0, nil, Err(503, "busy", "Try later")
			})
			if status != 503 || err == nil || err.Error() != "Try later" {
				t.Error(status, err)
			}
		}
		go run(a)
		<-entered
		go run(b)
		synctest.Wait()
		close(release)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatal("duplicate execution", calls.Load())
		}
	})
}

type blockedGet struct{ Store }

func (s blockedGet) Get(ctx context.Context, caller, key string) (Record, bool, error) {
	<-ctx.Done()
	return Record{}, false, ctx.Err()
}

type deadlineStore struct {
	*MemoryStore
	win bool
}

func (s *deadlineStore) read(ctx context.Context, caller, key string) (storedRecord, bool, error) {
	time.Sleep(3 * time.Second)
	return s.MemoryStore.read(ctx, caller, key)
}
func (s *deadlineStore) reserve(ctx context.Context, caller, key string, r Record) (bool, error) {
	if !s.win {
		<-ctx.Done()
		return false, ctx.Err()
	}
	ok, err := s.MemoryStore.reserve(ctx, caller, key, r)
	<-ctx.Done()
	return ok, err
}

func TestStoreDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		won := &deadlineStore{NewMemoryStore(), true}
		for _, store := range []Store{blockedGet{NewMemoryStore()}, &deadlineStore{NewMemoryStore(), false}, won} {
			start := time.Now()
			status, _, err := Do(t.Context(), store, "a", "deadline", nil, func() (int, any, error) { return 201, "ok", nil })
			if time.Since(start) != 10*time.Second {
				t.Fatal("deadline reset", time.Since(start))
			}
			if store != won {
				if status != 409 || err == nil {
					t.Fatal(status, err)
				}
				continue
			}
			if status != 201 || err != nil {
				t.Fatal(status, err)
			}
			if record, ok, err := won.Get(t.Context(), "a", "deadline"); err != nil || !ok || record.Status != 201 {
				t.Fatal(record, ok, err)
			}
		}
	})
}
