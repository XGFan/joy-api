package apikit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	_ "modernc.org/sqlite"
)

func TestKeys(t *testing.T) {
	for _, bad := range []string{"a:1,a:2", "a:1,b:1", "a: ", ":x", "a"} {
		if _, err := ParseClientKeys(bad); err == nil {
			t.Error(bad)
		}
	}
	keys, err := ParseClientKeys(" a : short , b : much-longer , c : end ")
	if err != nil {
		t.Fatal(err)
	}
	for token, name := range map[string]string{"short": "a", "much-longer": "b", "end": "c", "invalid": "", "": ""} {
		if got, ok := keys.Lookup(token); got != name || ok != (name != "") {
			t.Error(token, got, ok)
		}
	}
}

type testOutput struct {
	Body struct {
		Caller string `json:"caller"`
	}
}

type testInput struct {
	PageInput
	Count int `query:"count" minimum:"2"`
}

func program(t *testing.T, keys string, logs io.Writer, disable bool) http.Handler {
	k, err := ParseClientKeys(keys)
	if err != nil {
		t.Fatal(err)
	}
	api, h := NewProgramAPI(Options{Title: "Example", PublicURL: "https://example.com", Summary: "Example service", Description: "Demo", Keys: k, Logger: slog.New(slog.NewTextHandler(logs, nil)), DisableConventions: disable, Extensions: map[string]any{"x-mcp": MCP{URL: "https://example.com/mcp"}}})
	huma.Register(api, huma.Operation{OperationID: "listItems", Method: "GET", Path: "/v1/items", Summary: "List"}, func(ctx context.Context, in *testInput) (*testOutput, error) {
		if in.Limit != 20 {
			t.Errorf("limit %d", in.Limit)
		}
		o := &testOutput{}
		o.Body.Caller = CallerFrom(ctx)
		return o, nil
	})
	huma.Register(api, huma.Operation{OperationID: "startJob", Method: "POST", Path: "/v1/jobs", DefaultStatus: 202}, func(context.Context, *struct{}) (*Accepted, error) {
		return NewAccepted("job_1", JobQueued, "/v1/jobs/job_1", 3), nil
	})
	// 误注册在 /v1 之外的操作也不能从程序端口进入。
	huma.Register(api, huma.Operation{OperationID: "getInternal", Method: "GET", Path: "/internal/items", Summary: "Internal"}, func(ctx context.Context, _ *struct{}) (*testOutput, error) {
		return &testOutput{}, nil
	})
	return h
}

func request(h http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestProgram(t *testing.T) {
	logs := new(bytes.Buffer)
	h := program(t, "demo:sample", logs, false)
	disabled := program(t, "", io.Discard, true)
	for _, tc := range []struct {
		h          http.Handler
		path, auth string
		status     int
		want       string
	}{
		{disabled, "/v1/items", "Bearer sample", 404, "not_found"},
		{h, "/v1/items", "", 401, "unauthorized"},
		{h, "/v1/items", "Basic sample", 401, "unauthorized"},
		{h, "/v1/items", "Bearer wrong", 401, "unauthorized"},
		{h, "/v1/items", "Bearer sample", 200, `"caller":"demo"`},
		{h, "/v1/items?limit=101&count=1", "Bearer sample", 422, "invalid_request"},
	} {
		w := request(tc.h, "GET", tc.path, tc.auth)
		s := w.Body.String()
		if w.Code != tc.status || !strings.Contains(s, tc.want) || strings.Contains(s, "$schema") || w.Header().Get("Link") != "" {
			t.Error(w.Code, s)
		}
		if w.Code == 401 && w.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Error(w.Header())
		}
		if w.Code == 422 && (!strings.Contains(s, "query.limit") || !strings.Contains(s, "query.count")) {
			t.Error(s)
		}
	}
	for _, field := range []string{"caller=demo", "operationId=listItems", "method=GET", "path=/v1/items"} {
		if !strings.Contains(logs.String(), field) {
			t.Error(logs)
		}
	}
	for _, path := range []string{"/", "/v1/../api", "/openapi.yaml", "/openapi-3.0.json", "/docs", "/unknown", "/internal/items"} {
		w := request(h, "GET", path, "Bearer sample")
		if w.Code != 404 || !strings.Contains(w.Body.String(), "not_found") {
			t.Error(path, w.Code, w.Body.String())
		}
	}
	w := request(h, "POST", "/v1/jobs", "Bearer sample")
	if w.Code != 202 || w.Header().Get("Retry-After") != "3" {
		t.Error(w.Code, w.Header())
	}
	w = request(h, "GET", "/openapi.json", "")
	for _, part := range []string{`"/v1/items"`, `"summary":"Example service"`, `"version":"1"`, `"servers":[{"url":"https://example.com"}]`, `"x-conventions":"joy-v1"`, `"x-mcp"`, `"scheme":"bearer"`, `"security":[{"bearer":[]}]`, `#/components/schemas/Error"`, `"enum":["queued","running","succeeded","failed"]`} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), part) {
			t.Error(part, w.Body.String())
			break
		}
	}
	if w = request(disabled, "GET", "/openapi.json", ""); w.Code != 200 || strings.Contains(w.Body.String(), "x-conventions") {
		t.Error(w.Code)
	}
}

func TestErrors(t *testing.T) {
	Install()
	for status, code := range map[int]string{400: "invalid_request", 422: "invalid_request", 401: "unauthorized", 403: "forbidden", 404: "not_found", 409: "conflict", 429: "rate_limited", 502: "upstream_unavailable", 503: "upstream_unavailable", 500: "internal", 504: "internal"} {
		e := huma.NewError(status, "Message")
		b, _ := json.Marshal(e)
		if e.GetStatus() != status || string(b) != `{"error":"`+code+`","message":"Message"}` {
			t.Error(string(b))
		}
	}
}

func TestCursor(t *testing.T) {
	var n int
	if DecodeCursor(EncodeCursor(123), &n) != nil || n != 123 {
		t.Error(n)
	}
	for _, s := range []string{"*", "", EncodeCursor("wrong")} {
		if err, ok := DecodeCursor(s, &n).(*Error); !ok || err.Status != 422 || err.Code != "invalid_request" {
			t.Error(s)
		}
	}
}

func TestDo(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s, err := NewSQLStore(db, "requests")
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]Store{"memory": NewMemoryStore(), "sql": s} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			fn := func() (int, any, error) { return 201, calls.Add(1), nil }
			run := func(caller, key, body, want string) {
				status, resp, err := Do(t.Context(), store, caller, key, []byte(body), fn)
				raw, _ := json.Marshal(resp)
				if status != 201 || err != nil || string(raw) != want {
					t.Error(status, string(raw), err)
				}
			}
			run("a", "", "x", "1")
			run("a", "", "x", "2")
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() { run("a", "one", "x", "3") })
			}
			wg.Wait()
			run("a", "one", "x", "3")
			status, _, err := Do(t.Context(), store, "a", "one", []byte("other"), fn)
			if status != 409 || err.(*Error).Code != "conflict" {
				t.Error(status, err)
			}
			run("b", "one", "other", "4")
			if err := store.Put(t.Context(), "a", "one", Record{Status: 201, CreatedAt: time.Now().Add(-25 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			run("a", "one", "other", "5")
		})
	}
}

func TestMCPOnly(t *testing.T) {
	_, handler := NewProgramAPI(Options{Extensions: map[string]any{"x-mcp": MCP{
		URL: "https://example.com/mcp", Transport: "streamable-http", Auth: "Bearer", Tools: []MCPTool{},
	}}})
	w := request(handler, "GET", "/openapi.json", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"paths":{}`) {
		t.Error(w.Body.String())
	}
}

func TestSharedMux(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	api, h := NewProgramAPI(Options{
		Title: "Shared", Summary: "Shared mux", Description: "Shared mux.", PublicURL: "https://example.com",
		Mux: mux, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Authenticate: func(_ context.Context, token string) (string, bool) {
			if token == "nameless" {
				return "", true
			}
			return "svc", token == "service-key"
		},
	})
	type out struct {
		Body struct {
			Caller string `json:"caller"`
		}
	}
	huma.Register(api, huma.Operation{OperationID: "sendMessage", Method: "POST", Path: "/v1/messages", Summary: "Send"},
		func(ctx context.Context, _ *struct{}) (*out, error) {
			o := &out{}
			o.Body.Caller = CallerFrom(ctx)
			return o, nil
		})
	type pushIn struct {
		Key  string `path:"key"`
		Text string `path:"body"`
	}
	huma.Register(api, huma.Operation{OperationID: "pushBark", Method: "GET", Path: "/{key}/{body}", Summary: "Bark push",
		Security: NoAuth, Extensions: map[string]any{ProtocolExtension: "bark"}},
		func(ctx context.Context, in *pushIn) (*out, error) {
			o := &out{}
			o.Body.Caller = "bark:" + in.Key
			return o, nil
		})
	// A whitespace-only protocol name must not bypass bearer authentication.
	huma.Register(api, huma.Operation{OperationID: "getStatus", Method: "GET", Path: "/v1/status", Summary: "Status",
		Extensions: map[string]any{ProtocolExtension: "  \t "}},
		func(ctx context.Context, _ *struct{}) (*out, error) { return &out{}, nil })
	for _, tc := range []struct {
		method, path, auth string
		status             int
		want               string
	}{
		{"POST", "/v1/messages", "", 401, "unauthorized"},
		{"POST", "/v1/messages", "Bearer nameless", 401, "unauthorized"},
		{"GET", "/v1/status", "", 401, "unauthorized"},
		{"POST", "/v1/messages", "Bearer wrong", 401, "unauthorized"},
		{"POST", "/v1/messages", "Bearer service-key", 200, `"caller":"svc"`},
		{"GET", "/dev1/hello%2F%2Fworld", "", 200, `"caller":"bark:dev1"`},
		{"GET", "/healthz", "", 200, "ok"},
	} {
		w := request(h, tc.method, tc.path, tc.auth)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Error(tc.path, w.Code, w.Body.String())
		}
	}
	w := request(h, "GET", "/openapi.json", "")
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	bark := doc["paths"].(map[string]any)["/{key}/{body}"].(map[string]any)["get"].(map[string]any)
	if bark["x-protocol"] != "bark" || bark["responses"].(map[string]any)["401"] != nil {
		t.Error(bark)
	}
	if sec, _ := json.Marshal(bark["security"]); string(sec) != "[{}]" {
		t.Error(string(sec))
	}
}
