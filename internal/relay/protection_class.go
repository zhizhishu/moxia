package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
)

type ProtectionClass int

const (
	protectionRisk ProtectionClass = iota
	protectionOutage
)

// Only unmistakable availability failures are eligible for unattended probes.
func classifyProtection(status int, err error, retryAfter time.Duration) ProtectionClass {
	if retryAfter > 0 || (status != 0 && status != 502 && status != 503 && status != 504) {
		return protectionRisk
	}
	text := ""
	if up := upstreamErrorOf(err); up != nil {
		if up.hasRetryAfter {
			return protectionRisk
		}
		text = up.body
	} else if err != nil {
		text = err.Error()
	}
	text = strings.ToLower(strings.TrimSpace(text))
	if hasProtectionRiskText(text) {
		return protectionRisk
	}
	if status == 0 {
		var transport net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed) ||
			(errors.As(err, &transport) && transport.Timeout()) {
			return protectionOutage
		}
		return protectionRisk
	}
	if text == "" || strings.HasPrefix(text, "<!doctype html") || strings.HasPrefix(text, "<html") {
		return protectionOutage
	}
	for _, term := range []string{"overloaded", "at capacity", "temporarily unavailable", "service unavailable",
		"bad gateway", "gateway timeout", "upstream connect error"} {
		if strings.Contains(text, term) {
			return protectionOutage
		}
	}
	return protectionRisk
}

func hasProtectionRiskText(lower string) bool {
	for _, term := range []string{"risk", "ban", "suspend", "verif", "captcha", "cloudflare", "abuse",
		"flag", "rate limit", "rate_limit", "quota", "too many", "policy", "forbidden", "unauthorized", "denied", "blocked"} {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}
