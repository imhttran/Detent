package workflow

import (
	"time"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
)

type cooldownWindow struct {
	raw     time.Duration
	bounded time.Duration
	capped  bool
	until   time.Time
	source  string
	applied bool
}

func failureClassification(kind string) string {
	switch kind {
	case provider.ErrQuota:
		return "quota"
	case provider.ErrUnavailable, provider.ErrTimeout:
		return "availability"
	case provider.ErrPolicy:
		return "policy"
	case provider.ErrInvalidOutput, provider.ErrProvider, "result_failed", "verify_fail":
		return "task_failure"
	case "approval_rejected":
		return "approval"
	default:
		return "provider"
	}
}

func (i attemptInfo) retryCooldown(now time.Time) time.Duration {
	if i.providerErr == nil {
		return 0
	}
	return i.providerErr.Cooldown(now)
}

func (s *session) providerCooldowns() map[string]time.Time {
	if s.st.ProviderCooldowns == nil {
		s.st.ProviderCooldowns = map[string]time.Time{}
	}
	return s.st.ProviderCooldowns
}

// applyProviderCooldown computes the bounded cooldown for an eligible provider
// failure, merges it into the profile deadline, and persists it in workflow
// state so a resume or a concurrent task keeps respecting the provider signal.
func (s *session) applyProviderCooldown(info attemptInfo, kind string, now time.Time) cooldownWindow {
	if !provider.FallbackEligibleKind(kind) {
		return cooldownWindow{}
	}
	cfg := s.e.configFor(s.st)
	hasHint := info.providerErr != nil && (info.providerErr.RetryAfter > 0 || !info.providerErr.ResetAt.IsZero())
	raw := info.retryCooldown(now)
	source := ""
	if info.providerErr != nil {
		source = info.providerErr.RetryAfterSource
	}
	if raw <= 0 && kind == provider.ErrQuota && !hasHint {
		raw = cfg.QuotaCooldown
		source = "quota_default"
	}
	if raw <= 0 {
		return cooldownWindow{}
	}
	bounded := raw
	capped := false
	if cfg.MaxCooldown > 0 && bounded > cfg.MaxCooldown {
		bounded = cfg.MaxCooldown
		capped = true
	}
	if bounded <= 0 {
		return cooldownWindow{}
	}
	until := now.Add(bounded).UTC()
	cooldowns := s.providerCooldowns()
	if existing, ok := cooldowns[info.profile]; ok && existing.After(until) {
		until = existing.UTC()
	}
	cooldowns[info.profile] = until
	return cooldownWindow{raw: raw, bounded: bounded, capped: capped, until: until, source: source, applied: true}
}

// profileCooldownWait returns the remaining bounded wait for a profile and
// clears an expired deadline so subsequent dispatches return to the profile.
func (s *session) profileCooldownWait(profile string, now time.Time) (time.Duration, time.Time) {
	cooldowns := s.st.ProviderCooldowns
	if cooldowns == nil {
		return 0, time.Time{}
	}
	until, ok := cooldowns[profile]
	if !ok {
		return 0, time.Time{}
	}
	if !until.After(now) {
		delete(cooldowns, profile)
		return 0, time.Time{}
	}
	return until.Sub(now), until.UTC()
}

func (w cooldownWindow) addTo(detail map[string]any, kind string) {
	if detail == nil {
		return
	}
	detail["classification"] = failureClassification(kind)
	if !w.applied {
		return
	}
	detail["error_kind"] = kind
	detail["retry_after_ms"] = w.raw.Milliseconds()
	detail["cooldown_ms"] = w.bounded.Milliseconds()
	detail["cooldown_capped"] = w.capped
	detail["cooldown_until"] = w.until.UTC().Format(time.RFC3339Nano)
	if w.source != "" {
		detail["retry_after_source"] = w.source
	}
}

func (s *session) emitCooldown(taskKey string, info attemptInfo, kind string, w cooldownWindow, origin string) {
	if !w.applied {
		return
	}
	detail := map[string]any{
		"classification":  failureClassification(kind),
		"error_kind":      kind,
		"retry_after_ms":  w.raw.Milliseconds(),
		"cooldown_ms":     w.bounded.Milliseconds(),
		"cooldown_capped": w.capped,
		"cooldown_until":  w.until.UTC().Format(time.RFC3339Nano),
		"profile":         info.profile,
		"provider":        info.provider,
		"model":           info.model,
	}
	if w.source != "" {
		detail["retry_after_source"] = w.source
	}
	s.emit(state.ActorEngine, taskKey, info.attempt, state.EventCooldown, "scheduled", origin, detail)
}
