package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrKind classifies a provider failure.
type ErrKind string

// Error kinds.
const (
	KindRateLimit  ErrKind = "rate_limit"
	KindServer     ErrKind = "server"
	KindAuth       ErrKind = "auth"
	KindBadRequest ErrKind = "bad_request"
	KindNetwork    ErrKind = "network"
	KindCanceled   ErrKind = "canceled"
)

// Error is a classified provider failure.
type Error struct {
	Provider   string
	Kind       ErrKind
	Status     int
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s (status %d): %v", e.Provider, e.Kind, e.Status, e.Err)
}

// Unwrap returns the underlying cause.
func (e *Error) Unwrap() error { return e.Err }

// FallbackWorthy reports whether trying another provider could help. A bad
// request would fail the same way everywhere and a cancellation is the
// caller's choice, so neither qualifies.
func (e *Error) FallbackWorthy() bool {
	switch e.Kind {
	case KindRateLimit, KindServer, KindAuth, KindNetwork:
		return true
	case KindBadRequest, KindCanceled:
		return false
	default:
		return false
	}
}

// StatusError builds an *Error from an HTTP status and body excerpt.
func StatusError(provider string, status int, retryAfter time.Duration, body string) *Error {
	kind := KindBadRequest
	switch {
	case status == http.StatusTooManyRequests:
		kind = KindRateLimit
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		kind = KindAuth
	case status >= 500, status == http.StatusRequestTimeout:
		kind = KindServer
	}
	return &Error{Provider: provider, Kind: kind, Status: status, RetryAfter: retryAfter, Err: errors.New(body)}
}

// TransportError classifies a failure to talk to the provider at all.
func TransportError(ctx context.Context, provider string, err error) *Error {
	if ctx.Err() != nil {
		return &Error{Provider: provider, Kind: KindCanceled, Err: ctx.Err()}
	}
	return &Error{Provider: provider, Kind: KindNetwork, Err: err}
}

// ParseRetryAfter reads a Retry-After header holding delay seconds. Dates and
// garbage give zero.
func ParseRetryAfter(v string) time.Duration {
	var secs int
	if _, err := fmt.Sscanf(v, "%d", &secs); err != nil || secs < 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}
