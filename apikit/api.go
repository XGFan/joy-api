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
	Logger                                 *slog.Logger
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
	mux := http.NewServeMux()
	api := humago.New(mux, cfg)
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		if len(opts.Keys.entries) == 0 {
			_ = huma.WriteErr(api, ctx, 404, "Not found")
			return
		}
		scheme, token, _ := strings.Cut(ctx.Header("Authorization"), " ")
		name, ok := opts.Keys.Lookup(strings.TrimSpace(token))
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			ctx.SetHeader("WWW-Authenticate", "Bearer")
			_ = huma.WriteErr(api, ctx, 401, "Missing or invalid bearer token")
			return
		}
		logger.InfoContext(ctx.Context(), "Program request", "caller", name, "operationId", ctx.Operation().OperationID, "method", ctx.Method(), "path", ctx.URL().Path)
		next(huma.WithValue(ctx, callerKey{}, name))
	})
	// Huma v2.41 lazily initializes its spec cache without synchronization.
	var specMu sync.Mutex
	return api, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject ServeMux redirects and Huma's additional spec formats.
		_, pattern := mux.Handler(r)
		p := r.URL.Path
		clean := path.Clean(p)
		extraSpec := p == "/openapi.yaml" || p == "/openapi-3.0.json" || p == "/openapi-3.0.yaml"
		if !strings.Contains(pattern, " ") || (p != clean && p != clean+"/") || extraSpec {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(Error{404, "not_found", "Not found"})
			return
		}
		if pattern == "GET /openapi.json" {
			specMu.Lock()
			defer specMu.Unlock()
		}
		mux.ServeHTTP(w, r)
	})
}

func documentAuth(doc *huma.OpenAPI, op *huma.Operation) {
	schema := doc.Components.Schemas.Schema(reflect.TypeFor[Error](), true, "Error")
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		code := strconv.Itoa(status)
		if op.Responses[code] == nil {
			op.Responses[code] = &huma.Response{Description: http.StatusText(status), Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
		}
	}
}
