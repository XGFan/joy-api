package apikit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"error"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func (e *Error) GetStatus() int { return e.Status }

func Err(status int, code, msg string) error { return &Error{status, code, msg} }

func errorCode(status int) string {
	switch status {
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not_found"
	case 409:
		return "conflict"
	case 429:
		return "rate_limited"
	case 502, 503:
		return "upstream_unavailable"
	}
	if status >= 500 {
		return "internal"
	}
	return "invalid_request"
}

func newError(status int, msg string, errs ...error) huma.StatusError {
	if status == 422 {
		parts := []string{msg}
		for _, err := range errs {
			if d, ok := err.(huma.ErrorDetailer); ok && d.ErrorDetail().Location != "" {
				detail := d.ErrorDetail()
				parts = append(parts, detail.Location+": "+detail.Message)
			} else if err != nil {
				parts = append(parts, err.Error())
			}
		}
		msg = strings.Join(parts, "; ")
	}
	return &Error{status, errorCode(status), msg}
}

var install sync.Once

// Install configures Huma's process-wide error factories before registration.
func Install() {
	install.Do(func() {
		huma.NewError = newError
		huma.NewErrorWithContext = func(_ huma.Context, status int, msg string, errs ...error) huma.StatusError {
			return newError(status, msg, errs...)
		}
	})
}

func isStatusError(err error) bool {
	var se huma.StatusError
	return errors.As(err, &se)
}

func internalError() *Error { return &Error{500, "internal", "Internal server error"} }

func normalize(err error) *Error {
	var se huma.StatusError
	if errors.As(err, &se) {
		if e, ok := se.(*Error); ok {
			return e
		}
		return &Error{se.GetStatus(), errorCode(se.GetStatus()), se.Error()}
	}
	return internalError()
}

// Huma commits the status before marshaling. Stage only transformed bodies,
// leaving streams and raw byte responses on the original writer.
type embeddedContext = huma.Context
type stagedResponse struct {
	embeddedContext
	encoding bool
	failure  *Error
	status   int
	buf      bytes.Buffer
}
type responseKey struct{}

func (s *stagedResponse) Unwrap() huma.Context { return s.embeddedContext }
func (s *stagedResponse) Status() int {
	if s.encoding {
		return s.status
	}
	return s.embeddedContext.Status()
}

func (s *stagedResponse) SetStatus(status int) {
	if !s.encoding {
		s.embeddedContext.SetStatus(status)
		return
	}
	s.status = status
}

func (s *stagedResponse) BodyWriter() io.Writer {
	if !s.encoding {
		return s.embeddedContext.BodyWriter()
	}
	return &s.buf
}

func stageBody(ctx huma.Context, _ string, v any) (any, error) {
	if s, ok := ctx.Context().Value(responseKey{}).(*stagedResponse); ok {
		s.encoding = true
		if e, ok := v.(huma.StatusError); ok {
			ctx.SetHeader("Content-Type", "application/json")
			s.failure = normalize(e)
			return s.failure, nil
		}
	}
	return v, nil
}

func stageResponse(ctx huma.Context, next func(huma.Context)) {
	if isProtocol(ctx.Operation()) {
		next(ctx)
		return
	}
	s := &stagedResponse{embeddedContext: ctx}
	defer func() {
		p := recover()
		if !s.encoding {
			if p != nil {
				panic(p)
			}
			return
		}
		// A StatusError may have requested an incompatible format via
		// ContentTypeFilter. Its status and error envelope still take priority.
		if s.failure != nil || p != nil {
			if s.failure == nil {
				s.failure = internalError()
			}
			_, w := humago.Unwrap(ctx)
			w.Header().Del("Content-Length")
			ctx.SetHeader("Content-Type", "application/json")
			ctx.SetStatus(s.failure.Status)
			_ = json.NewEncoder(ctx.BodyWriter()).Encode(s.failure)
			return
		}
		ctx.SetStatus(s.status)
		if s.buf.Len() != 0 {
			_, _ = ctx.BodyWriter().Write(s.buf.Bytes())
		}
	}()
	next(huma.WithValue(s, responseKey{}, s))
}
