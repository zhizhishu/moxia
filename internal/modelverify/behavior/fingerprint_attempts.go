package behavior

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/modelverify/fingerprint"
)

// Add only local settings and enumerated response evidence, never headers, URLs or raw explanations.
func newSampleSlots(qs []fingerprint.Challenge, mode, target, claimed string) []map[string]any {
	out := make([]map[string]any, len(qs))
	if claimed == "" {
		claimed = target
	}
	for i, q := range qs {
		out[i] = map[string]any{
			"index": i, "expected": q.ExpectedCount, "minimum": fingerprintRefillFloor(q.ExpectedCount),
			"language": fingerprint.LanguageNames[q.Language], "mode": mode, "state": "not_attempted",
			"requested_model": safeModelLabel(claimed), "configured_target": safeModelLabel(target),
			"requested_max_tokens": fingerprintMaxTokens,
			"wire_parameters":      "unknown", "wire_reason": "sender_does_not_expose_request",
			"attempts": []map[string]any{},
		}
	}
	return out
}

func safeModelLabel(s string) string {
	if len(s) > 160 || strings.HasPrefix(s, "sk-") {
		return ""
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_.:/", r) {
			return ""
		}
	}
	if strings.Contains(s, "://") {
		return ""
	}
	return s
}

func safeFinishReason(s string) string {
	switch s {
	case "", "stop", "length", "max_tokens", "end_turn", "content_filter", "tool_calls", "stop_sequence":
		return s
	default:
		return "other"
	}
}

func failureKind(err error) (string, int) {
	if errors.Is(err, context.Canceled) {
		return "canceled", 0
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline", 0
	}
	var status *modelverify.UpstreamStatusError
	if errors.As(err, &status) && status != nil {
		if status.Status == 0 {
			return "transport", 0
		}
		if status.Status >= 100 && status.Status <= 599 {
			return "http_error", status.Status
		}
	}
	return "unclassified", 0
}

func safeFingerprintError(err error) error {
	kind, status := failureKind(err)
	switch kind {
	case "canceled":
		return context.Canceled
	case "deadline":
		return context.DeadlineExceeded
	case "http_error", "transport":
		return &modelverify.UpstreamStatusError{Status: status, Err: errors.New(kind)}
	default:
		return errors.New(kind)
	}
}

func attemptEvidence(n int, start time.Time, resp modelverify.Response, err error, floor int) map[string]any {
	row := map[string]any{"ordinal": n, "elapsed_ms": time.Since(start).Milliseconds()}
	if err != nil {
		kind, status := failureKind(err)
		row["reason"] = kind
		if status != 0 {
			row["http_status"] = status
		}
		return row
	}
	parsed := 0
	if !resp.ContentFromReasoning {
		parsed = len(fingerprint.ParseNumbers(resp.Content))
	}
	row["parsed"], row["finish_reason"] = parsed, safeFinishReason(resp.FinishReason)
	switch {
	case isTruncated(resp.FinishReason) && (resp.ContentFromReasoning || strings.TrimSpace(resp.Content) == "" || resp.Usage.Reasoning > 0):
		row["reason"] = "thinking_budget"
	case parsed >= floor:
		row["reason"] = "accepted"
	case isTruncated(resp.FinishReason):
		row["reason"] = "truncated"
	default:
		row["reason"] = "too_few_numbers"
	}
	if resp.Usage.Prompt > 0 {
		row["prompt_tokens"] = resp.Usage.Prompt
	}
	if resp.Usage.Completion > 0 {
		row["completion_tokens"] = resp.Usage.Completion
	}
	if resp.Usage.ReasoningReported || resp.Usage.Reasoning > 0 {
		row["reasoning_tokens"] = resp.Usage.Reasoning
	}
	return row
}

func mergeSampleAttempts(slot map[string]any, a fingerprintAnswer) {
	if len(a.history) == 0 {
		return
	}
	slot["attempts"] = a.history
	last := a.history[len(a.history)-1]
	slot["state"] = last["reason"]
	if parsed, ok := last["parsed"]; ok {
		slot["parsed"] = parsed
	}
	slot["accepted"] = last["reason"] == "accepted"
}

// Delay only refills; do not spend another request when the remaining deadline won't cover backoff.
func waitFingerprintRefill(ctx context.Context) error {
	const delay = 250 * time.Millisecond
	if d, ok := ctx.Deadline(); ok && time.Until(d) <= delay {
		return context.DeadlineExceeded
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
