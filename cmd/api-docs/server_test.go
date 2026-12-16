package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XGFan/joy-api/internal/render"
)

func sample(t *testing.T) []byte {
	raw, err := os.ReadFile("../../internal/render/testdata/standard.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestServe(t *testing.T) {
	var count atomic.Int32
	var down atomic.Bool
	raw := sample(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if down.Load() {
			w.WriteHeader(503)
			return
		}
		w.Write(raw)
	}))
	defer upstream.Close()
	s := newServer(config{"docs.example.com", []service{{"example.com", upstream.URL}}})
	check := func(host, path string, status int, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+path, nil))
		if w.Code != status || !bytes.Contains(w.Body.Bytes(), []byte(body)) {
			t.Errorf("%s %s: %d %.120s", host, path, w.Code, w.Body.String())
		}
		if status == 200 && strings.HasSuffix(path, ".txt") && w.Header().Get("Content-Type") != "text/markdown; charset=utf-8" {
			t.Error(w.Header())
		}
	}
	check("unknown.example.com", "/llms.txt", 404, "")
	check("unknown.example.com", "/healthz", 200, "ok")
	check("example.com", "/openapi.json", 404, "")
	check("example.com", "/docs", 200, `spec-url="/openapi.json"`)
	check("example.com", "/docs/", 200, "rapidoc-min.js")
	check("example.com", "/docs/rapidoc-min.js", 200, "rapi-doc")
	check("example.com", "/docs/tokens.css", 200, "--joy-bg")
	check("docs.example.com", "/docs/tokens.css", 200, "--joy-font-sans")
	if count.Load() != 0 {
		t.Fatal("unexpected fetch")
	}
	down.Store(true)
	check("example.com", "/llms.txt", 502, `{"error":"upstream_unavailable"}`)
	cache := s.specs["example.com"]
	check("example.com", "/llms.txt", 502, "upstream_unavailable")
	if count.Load() != 1 {
		t.Fatal("expected backoff")
	}
	cache.expires = time.Time{}
	down.Store(false)
	check("EXAMPLE.com:443", "/llms.txt", 200, "https://example.com/docs")
	check("example.com", "/llms-full.txt", 200, "### GET")
	check("docs.example.com", "/", 200, "Mail")
	check("docs.example.com", "/llms.txt", 200, "# Joy services")
	if count.Load() != 2 || time.Until(cache.expires) < 59*time.Second {
		t.Fatal("cache miss or incorrect TTL")
	}
	cache.expires = time.Now().Add(-time.Second)
	down.Store(true)
	check("example.com", "/llms.txt", 200, "# Mail")
	cache.mu.Lock()
	done := cache.refreshing
	cache.mu.Unlock()
	if done != nil {
		<-done
	}
	if count.Load() != 3 {
		t.Fatal("no refresh")
	}
}

func TestRedirectBlocked(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer dst.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dst.URL, 302) }))
	defer src.Close()
	if _, err := fetch(t.Context(), src.URL); err == nil {
		t.Fatal("expected upstream failure")
	}
}

func TestLintCommand(t *testing.T) {
	raw := sample(t)
	var bad atomic.Bool
	var pushed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/push" {
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer example" {
				t.Error("bad push request")
			}
			q := r.URL.Query()
			if bad.Load() {
				if q.Get("success") != "false" || len([]rune(q.Get("error"))) != 400 {
					t.Error(q)
				}
			} else if q.Get("success") != "true" || q.Get("error") != "" {
				t.Error(q)
			}
			pushed.Add(1)
			w.WriteHeader(500)
			return
		}
		if bad.Load() {
			fmt.Fprint(w, `{}`)
			return
		}
		w.Write(raw)
	}))
	defer upstream.Close()
	t.Setenv("GATUS_PUSH_URL", upstream.URL+"/push")
	t.Setenv("GATUS_PUSH_TOKEN", "example")
	path := t.TempDir() + "/config.yaml"
	cfg := "docs_host: docs.example.com\nservices:\n"
	for _, host := range []string{"one.example.com", "two.example.com"} {
		cfg += "  - host: " + host + "\n    openapi: " + upstream.URL + "/openapi.json\n"
	}
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	args := []string{"lint", "--config", path}
	if err := run(args, &b); err != nil || strings.Count(b.String(), ": OK") != 2 {
		t.Fatal(err, b.String())
	}
	bad.Store(true)
	b.Reset()
	if err := run(append(args, "--push-url", upstream.URL+"/push", "--push-token", "example"), &b); err == nil || strings.Count(b.String(), ": FAIL") != 2 || !strings.Contains(b.String(), "info.title") {
		t.Fatal(err, b.String())
	}
	if pushed.Load() != 2 {
		t.Error("push count", pushed.Load())
	}
}

func TestPeriodicLint(t *testing.T) {
	calls := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case calls <- r.URL.Path:
		default:
		}
		w.WriteHeader(503)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := config{"docs.example.com", []service{{"example.com", srv.URL + "/spec"}}}
	l := linter{cfg, srv.URL + "/push", "", io.Discard}
	done := make(chan struct{})
	go func() { defer close(done); l.periodic(ctx, 20*time.Millisecond) }()
	for _, want := range []string{"/spec", "/push", "/spec", "/push"} {
		select {
		case got := <-calls:
			if got != want {
				t.Error(got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("periodic lint stopped")
		}
	}
	cancel()
	<-done
}

func TestNonblockingRefresh(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	raw := sample(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		w.Write(raw)
	}))
	defer upstream.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s := newServer(config{"docs.example.com", []service{{"example.com", upstream.URL}}})
	c := s.specs["example.com"]
	returned := make(chan string, 1)
	go func() {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://docs.example.com/", nil))
		returned <- w.Body.String()
	}()
	select {
	case index := <-returned:
		if !strings.Contains(index, "example.com/docs") {
			t.Fatal(index)
		}
	case <-time.After(time.Second):
		t.Fatal("cold index blocked")
	}
	<-started
	c.mu.Lock()
	c.doc = render.Document{"info": map[string]any{"title": "Previous"}}
	done := c.refreshing
	c.mu.Unlock()
	for range 10 {
		if c.get(t.Context()).Service("").Title != "Previous" {
			t.Fatal("lost stale document")
		}
	}
	unblock()
	<-done
	if calls.Load() != 1 || c.get(t.Context()).Service("").Title != "Mail" {
		t.Fatal("refresh failed", calls.Load())
	}
}

func TestInvalidRefresh(t *testing.T) {
	for _, raw := range []string{
		`{"openapi":"3.1.bad","info":{"title":"Mail"},"paths":{"/items":{"get":{}}}}`,
		`{"openapi":"3.1.0","info":{"title":" "},"paths":{"/items":{"get":{}}}}`,
		`{"openapi":"3.1.0","info":{"title":"Mail"},"paths":{}}`,
		`{"openapi":"3.1.0","info":{"title":"Mail"},"paths":{"/items":{"get":null}}}`,
		`{"openapi":"3.0.0","info":{},"paths":{}}`,
		`{"openapi":"3.1.0","info":[],"paths":{}}`,
		`{"openapi":"3.1.0","info":{},"paths":null}`,
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, raw) }))
		c := &cachedSpec{endpoint: upstream.URL, doc: render.Document{"old": true}}
		c.get(t.Context())
		c.mu.Lock()
		done := c.refreshing
		c.mu.Unlock()
		if done != nil {
			<-done
		}
		upstream.Close()
		if c.doc["old"] != true || time.Until(c.expires) < 25*time.Second {
			t.Fatal(raw)
		}
	}
}

func TestDocsHeaders(t *testing.T) {
	s := newServer(config{"docs.example.com", []service{{Host: "example.com"}}})
	for _, path := range []string{"/docs", "/docs/", "/docs/docs.js"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://example.com"+path, nil))
		if path == "/docs/docs.js" {
			if w.Code != 200 || !strings.Contains(w.Body.String(), "applyTheme") || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
				t.Fatal(path)
			}
			continue
		}
		if w.Header().Get("Content-Security-Policy") != "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("X-Content-Type-Options") != "nosniff" || strings.Contains(w.Body.String(), "<script>") {
			t.Fatal(path, w.Header())
		}
	}
}
