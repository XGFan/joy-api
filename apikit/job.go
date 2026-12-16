package apikit

import "github.com/danielgtaylor/huma/v2"

type JobStatus string

const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobSucceeded JobStatus = "succeeded"
	JobFailed    JobStatus = "failed"
)

func (JobStatus) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: "string", Enum: []any{JobQueued, JobRunning, JobSucceeded, JobFailed}}
}

type JobError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

type Accepted struct {
	Status     int
	RetryAfter int `header:"Retry-After"`
	Body       AcceptedBody
}

type AcceptedBody struct {
	ID      string    `json:"id"`
	Status  JobStatus `json:"status"`
	PollURL string    `json:"poll_url"`
}

// NewAccepted creates a polling response. Set the Huma operation's DefaultStatus to 202.
func NewAccepted(id string, status JobStatus, pollURL string, retryAfter int) *Accepted {
	return &Accepted{202, max(0, retryAfter), AcceptedBody{id, status, pollURL}}
}
