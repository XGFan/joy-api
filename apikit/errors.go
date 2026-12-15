package apikit

import (
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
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
