package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type config struct {
	DocsHost string    `yaml:"docs_host"`
	Services []service `yaml:"services"`
}

type service struct {
	Host    string `yaml:"host"`
	OpenAPI string `yaml:"openapi"`
}

func loadConfig(path string) (config, error) {
	var cfg config
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	cfg.DocsHost = strings.ToLower(strings.TrimSpace(cfg.DocsHost))
	if cfg.DocsHost == "" || len(cfg.Services) == 0 {
		return cfg, fmt.Errorf("docs_host and services are required")
	}
	seen := map[string]bool{cfg.DocsHost: true}
	for i := range cfg.Services {
		s := &cfg.Services[i]
		s.Host = strings.ToLower(strings.TrimSpace(s.Host))
		u, err := url.Parse(s.OpenAPI)
		if s.Host == "" || seen[s.Host] || err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return cfg, fmt.Errorf("invalid or duplicate service at index %d", i)
		}
		seen[s.Host] = true
	}
	return cfg, nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "serve" && args[0] != "lint") {
		return fmt.Errorf("usage: api-docs serve|lint --config <file>")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := flags.String("config", "", "YAML config file")
	pushURL := flags.String("push-url", os.Getenv("GATUS_PUSH_URL"), "Gatus external endpoint")
	token := flags.String("push-token", os.Getenv("GATUS_PUSH_TOKEN"), "Gatus bearer token")
	var addr string
	var interval time.Duration
	if args[0] == "serve" {
		flags.StringVar(&addr, "addr", ":8080", "HTTP listen address")
		flags.DurationVar(&interval, "lint-interval", 0, "run lint one minute after startup and periodically (0 disables)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if interval < 0 || flags.NArg() != 0 {
		return fmt.Errorf("invalid arguments")
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	l := linter{cfg, *pushURL, *token, out}
	if args[0] == "lint" {
		return l.check(context.Background())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if interval > 0 {
		go l.periodic(ctx, interval)
	}
	server := http.Server{Addr: addr, Handler: newServer(cfg), ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}
