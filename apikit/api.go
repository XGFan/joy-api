// Package apikit implements the Joy program API conventions.
package apikit

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type Options struct {
	Title, Summary, Description, PublicURL string
	DisableConventions                     bool
	Extensions                             map[string]any
	Keys                                   Keys
	// Authenticate replaces the Keys lookup for services that keep their own
	// credentials (service keys, bot tokens). It receives the bearer token.
	Authenticate func(ctx context.Context, token string) (caller string, ok bool)
	// Mux registers operations on an existing ServeMux and skips the path
	// whitelist. Only for ports without tinyauth routes.
	Mux    *http.ServeMux
	Logger *slog.Logger
}

// ProtocolExtension marks a protocol-compatible operation (such as Bark). It
// authenticates by its own protocol and is exempt from the joy-v1 conventions.
const ProtocolExtension = "x-protocol"

// NoAuth documents an operation that needs no bearer token.
var NoAuth = []map[string][]string{{}}

func isProtocol(op *huma.Operation) bool {
	name, _ := op.Extensions[ProtocolExtension].(string)
	return strings.TrimSpace(name) != ""
}

type callerKey struct{}

func CallerFrom(ctx context.Context) string {
	name, _ := ctx.Value(callerKey{}).(string)
	return name
}

func NewProgramAPI(opts Options) (huma.API, http.Handler) {
	Install()
	cfg := huma.DefaultConfig(opts.Title, "1")
	cfg.CreateHooks = nil
	cfg.Transformers = []huma.Transformer{stageBody}
	cfg.OpenAPIPath = ""
	cfg.DocsPath = ""
	cfg.SchemasPath = ""
	// Huma v2.41 has no dedicated Info.Summary field.
	cfg.Info.Extensions = map[string]any{"summary": opts.Summary}
	cfg.Info.Description = opts.Description
	cfg.Servers = []*huma.Server{{URL: opts.PublicURL}}
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{"bearer": {Type: "http", Scheme: "bearer"}}
	cfg.Security = []map[string][]string{{"bearer": {}}}
	cfg.Extensions = map[string]any{}
	maps.Copy(cfg.Extensions, opts.Extensions)
	// Huma omits empty paths. Keep the same map for MCP-only documents.
	cfg.Paths = make(map[string]*huma.PathItem)
	cfg.Extensions["paths"] = cfg.Paths
	if !opts.DisableConventions {
		cfg.Extensions["x-conventions"] = "joy-v1"
	}
	cfg.OnAddOperation = []huma.AddOpFunc{documentAuth}
	mux := opts.Mux
	if mux == nil {
		mux = http.NewServeMux()
	}
	api := humago.New(mux, cfg)
	api.UseMiddleware(stageResponse)
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		if isProtocol(ctx.Operation()) {
			next(ctx)
			return
		}
		if opts.Authenticate == nil && len(opts.Keys.entries) == 0 {
			_ = huma.WriteErr(api, ctx, 404, "Not found")
			return
		}
		scheme, token, _ := strings.Cut(ctx.Header("Authorization"), " ")
		token = strings.TrimSpace(token)
		var name string
		ok := strings.EqualFold(scheme, "Bearer") && token != ""
		if ok && opts.Authenticate != nil {
			name, ok = opts.Authenticate(ctx.Context(), token)
			ok = ok && name != ""
		} else if ok {
			name, ok = opts.Keys.Lookup(token)
		}
		if !ok {
			ctx.SetHeader("WWW-Authenticate", "Bearer")
			_ = huma.WriteErr(api, ctx, 401, "Missing or invalid bearer token")
			return
		}
		logger.InfoContext(ctx.Context(), "Program request", "caller", name, "operationId", ctx.Operation().OperationID, "method", ctx.Method(), "path", ctx.URL().Path)
		next(huma.WithValue(ctx, callerKey{}, name))
	})
	// Register directly on the mux so callers serving it themselves also
	// share a single immutable snapshot taken after operation registration.
	spec := sync.OnceValues(func() ([]byte, error) { return json.Marshal(api.OpenAPI()) })
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := spec()
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(500)
			_ = json.NewEncoder(w).Encode(internalError())
			return
		}
		w.Header().Set("Content-Type", "application/openapi+json")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})
	if opts.Mux != nil {
		return api, mux
	}
	return api, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject ServeMux redirects and Huma's additional spec formats.
		_, pattern := mux.Handler(r)
		p := r.URL.Path
		clean := path.Clean(p)
		allowed := p == "/openapi.json" || strings.HasPrefix(p, "/v1/")
		if !allowed || !strings.Contains(pattern, " ") || (p != clean && p != clean+"/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(Error{404, "not_found", "Not found"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func documentAuth(doc *huma.OpenAPI, op *huma.Operation) {
	if isProtocol(op) {
		return
	}
	schema := doc.Components.Schemas.Schema(reflect.TypeFor[Error](), true, "Error")
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		code := strconv.Itoa(status)
		if op.Responses[code] == nil {
			op.Responses[code] = &huma.Response{Description: http.StatusText(status), Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
		}
	}
}
