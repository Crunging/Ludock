// Package api defines the wire contract shared by the panel and command line.
// Mutations use URL-encoded fields, except for streamed file bodies.
package api

const (
	Prefix     = "/api/v1"
	CSRFHeader = "X-CSRF-Token"
	MaxListing = 1 << 20
)

type Problem struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	RetryAfterMs int64  `json:"retryAfterMs,omitempty"`
}

type Failure struct {
	Error Problem `json:"error"`
}
