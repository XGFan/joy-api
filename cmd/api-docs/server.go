package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/XGFan/joy-api/internal/render"
)

//go:embed rapidoc-min.js
var rapidoc []byte

//go:embed tokens.css
var tokens []byte

//go:embed docs.html
var docs []byte

// Never follow a redirect outside the configured endpoint.
var client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func fetch(ctx context.Context, endpoint string) (render.Document, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream URL")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("upstream HTTP %d", resp.StatusCode)
	}
	const maxBytes = 32 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	var doc render.Document
	if err != nil || len(b) > maxBytes || json.Unmarshal(b, &doc) != nil || doc == nil {
		return nil, fmt.Errorf("invalid OpenAPI JSON")
	}
	return doc, nil
}

type cachedSpec struct {
	mu       sync.Mutex
	endpoint string
	doc      render.Document
	expires  time.Time
}

func (c *cachedSpec) get(ctx context.Context) render.Document {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return c.doc
	}
	doc, err := fetch(ctx, c.endpoint)
	if err == nil && doc["openapi"] != nil && doc["info"] != nil {
		c.doc = doc
		c.expires = time.Now().Add(time.Minute)
	}
	return c.doc
}

type server struct {
	cfg   config
	specs map[string]*cachedSpec
}

func newServer(cfg config) *server {
	s := &server{cfg, map[string]*cachedSpec{}}
	for _, svc := range cfg.Services {
		s.specs[svc.Host] = &cachedSpec{endpoint: svc.OpenAPI}
	}
	return s
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(502)
	io.WriteString(w, `{"error":"upstream_unavailable"}`)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/healthz" {
		io.WriteString(w, "ok\n")
		return
	}
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	c := s.specs[host]
	if c == nil && host != s.cfg.DocsHost {
		http.NotFound(w, r)
		return
	}
	if path == "/docs/tokens.css" {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Write(tokens)
		return
	}
	if host == s.cfg.DocsHost {
		if path != "/" && path != "/llms.txt" {
			http.NotFound(w, r)
			return
		}
		s.index(w, r)
		return
	}
	switch path {
	case "/docs", "/docs/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(docs)
	case "/docs/rapidoc-min.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Write(rapidoc)
	case "/llms.txt", "/llms-full.txt":
		doc := c.get(r.Context())
		if doc == nil {
			unavailable(w)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		base := "https://" + host
		if path == "/llms.txt" {
			io.WriteString(w, doc.Short(base))
		} else {
			io.WriteString(w, doc.Full(base))
		}
	default:
		http.NotFound(w, r)
	}
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	entries := make([]render.Service, len(s.cfg.Services))
	var wg sync.WaitGroup
	for i, svc := range s.cfg.Services {
		wg.Go(func() {
			if doc := s.specs[svc.Host].get(r.Context()); doc != nil {
				entries[i] = doc.Service(svc.Host)
			}
		})
	}
	wg.Wait()
	for _, entry := range entries {
		if entry.Host == "" {
			unavailable(w)
			return
		}
	}
	if r.URL.Path == "/llms.txt" {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		io.WriteString(w, render.Index(entries))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = render.IndexHTML.Execute(w, entries)
}
