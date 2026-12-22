package provider

import "fmt"

const (
	ProfilePrimary  = "primary"
	ProfileFallback = "fallback"
	ProfileReviewer = "reviewer"

	ErrTimeout       = "timeout"
	ErrUnavailable   = "unavailable"
	ErrPolicy        = "policy"
	ErrInvalidOutput = "invalid_output"
	ErrProvider      = "provider"
)

type Error struct {
	Kind              string
	Message           string
	ExitCode          int
	PermissionDenials []string
}

func (e *Error) Error() string {
	return fmt.Sprintf("provider %s: %s", e.Kind, e.Message)
}

func (e *Error) FallbackEligible() bool {
	return e.Kind == ErrTimeout || e.Kind == ErrUnavailable
}

func NewError(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}
