package provider

import (
	"fmt"
	"time"
)

const (
	ProfilePrimary  = "primary"
	ProfileFallback = "fallback"
	ProfileReviewer = "reviewer"

	ErrTimeout       = "timeout"
	ErrUnavailable   = "unavailable"
	ErrQuota         = "quota"
	ErrPolicy        = "policy"
	ErrInvalidOutput = "invalid_output"
	ErrProvider      = "provider"
)

type Error struct {
	Kind              string
	Message           string
	ExitCode          int
	PermissionDenials []string
	// RetryAfter is the relative cooldown requested by the provider, if any.
	RetryAfter time.Duration
	// ResetAt is the absolute time a provider says availability resets.
	ResetAt time.Time
	// RetryAfterSource records which provider signal supplied retry/reset data.
	RetryAfterSource string
}

func (e *Error) Error() string {
	return fmt.Sprintf("provider %s: %s", e.Kind, e.Message)
}

// FallbackEligibleKind reports whether a failure kind may use configured
// fallback after retry rules are applied.
func FallbackEligibleKind(kind string) bool {
	return kind == ErrTimeout || kind == ErrUnavailable || kind == ErrQuota
}

func (e *Error) FallbackEligible() bool {
	return e != nil && FallbackEligibleKind(e.Kind)
}

// Cooldown returns the provider-requested wait before retrying the profile,
// using the larger of a relative retry-after and an absolute reset hint.
func (e *Error) Cooldown(now time.Time) time.Duration {
	if e == nil {
		return 0
	}
	var d time.Duration
	if e.RetryAfter > d {
		d = e.RetryAfter
	}
	if !e.ResetAt.IsZero() {
		if remaining := e.ResetAt.Sub(now); remaining > d {
			d = remaining
		}
	}
	if d < 0 {
		return 0
	}
	return d
}

func NewError(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}
