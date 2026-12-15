package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type linter struct {
	cfg            config
	pushURL, token string
	out            io.Writer
}

func (l linter) periodic(ctx context.Context, interval time.Duration) {
	// NetworkPolicy rules reach a new pod's IP a few seconds after it starts;
	// an immediate first run reports those upstreams as unreachable.
	select {
	case <-ctx.Done():
		return
	case <-time.After(min(interval, time.Minute)):
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := l.check(ctx); err != nil {
			log.Print(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (l linter) check(ctx context.Context) error {
	var failures []string
	for _, s := range l.cfg.Services {
		doc, err := fetch(ctx, s.OpenAPI)
		var issues []string
		if err != nil {
			issues = []string{err.Error()}
		} else {
			issues = doc.Lint()
		}
		if len(issues) == 0 {
			fmt.Fprintf(l.out, "%s: OK\n", s.Host)
			continue
		}
		fmt.Fprintf(l.out, "%s: FAIL\n", s.Host)
		for _, issue := range issues {
			fmt.Fprintf(l.out, "  - %s\n", issue)
			failures = append(failures, s.Host+": "+issue)
		}
	}
	if l.pushURL != "" {
		if err := l.push(ctx, strings.Join(failures, "; ")); err != nil {
			log.Printf("Gatus push failed: %v", err)
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("lint failed with %d issues", len(failures))
	}
	return nil
}

func (l linter) push(ctx context.Context, message string) error {
	u, err := url.Parse(l.pushURL)
	if err != nil {
		return fmt.Errorf("invalid push URL")
	}
	q := u.Query()
	q.Set("success", strconv.FormatBool(message == ""))
	chars := []rune(message)
	q.Set("error", string(chars[:min(400, len(chars))]))
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "POST", u.String(), nil)
	if err != nil {
		return fmt.Errorf("invalid push request")
	}
	if l.token != "" {
		req.Header.Set("Authorization", "Bearer "+l.token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("endpoint unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
