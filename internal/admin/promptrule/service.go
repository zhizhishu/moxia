// Package promptrule owns administrator rule and manual red-team orchestration.
// Shared prompt/redteamlab cores and op persistence remain authoritative.
package promptrule

import "errors"

// Service is shared by the rule and red-team HTTP adapters. Execution exclusion
// and cancellation are process-wide, including across Service instances.
type Service struct{}

func New() *Service { return &Service{} }

type ErrorKind int

const (
	Invalid ErrorKind = iota + 1
	NotFound
	Forbidden
	Conflict
	Unavailable
	Upstream
)

type serviceError struct {
	kind    ErrorKind
	message string
	cause   error
}

func (e *serviceError) Error() string { return e.message }
func (e *serviceError) Unwrap() error { return e.cause }

func failure(kind ErrorKind, message string) error {
	return &serviceError{kind: kind, message: message}
}

// Kind lets adapters select a transport status without inspecting error text.
func Kind(err error) ErrorKind {
	var target *serviceError
	if errors.As(err, &target) {
		return target.kind
	}
	return Unavailable
}
