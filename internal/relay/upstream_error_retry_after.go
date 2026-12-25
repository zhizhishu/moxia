package relay

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 {
			return d, true
		}
		return 0, false
	}
	return 0, false
}

// retryAfterFromHeader extracts an upstream-provided cooldown from a response's
// Retry-After header, used to back off a rate-limited channel/key precisely
// instead of guessing a fixed duration.
func retryAfterFromHeader(h http.Header) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}
	return parseRetryAfter(h.Get("Retry-After"))
}

// retryAfterFromError returns the upstream Retry-After cooldown carried by an
// upstreamError, if the upstream provided one.
func retryAfterFromError(err error) (time.Duration, bool) {
	var upErr *upstreamError
	if errors.As(err, &upErr) && upErr != nil && upErr.hasRetryAfter {
		return upErr.retryAfter, true
	}
	return 0, false
}

// upstreamRetryAfter reports the upstream Retry-After hint carried by err, or zero
// when the upstream did not supply one. A zero value means "no pacing instruction",
// so callers can treat it as "no opinion" without a separate presence flag.
func upstreamRetryAfter(err error) time.Duration {
	value, ok := retryAfterFromError(err)
	if !ok {
		return 0
	}
	return value
}

func recoveryWaitFromError(err error) time.Duration {
	if err == nil {
		return 0
	}
	if wait := upstreamRetryAfter(err); wait > 0 {
		return wait
	}
	var localErr *localRelayError
	if errors.As(err, &localErr) && localErr != nil {
		return localErr.retryAfter
	}
	return 0
}
