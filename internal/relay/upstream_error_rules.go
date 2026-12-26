package relay

import (
	"net/http"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// Only called for a genuine upstream HTTP failure after caller faults, policy
// refusals and local authorization decisions have been classified.
func supplierFailureProjection(up *upstreamError, s clientErrorScope) (int, string, string, string) {
	if up == nil || up.policyDenial || upstreamErrorBodyMode() != dbmodel.UpstreamErrorModeCustom {
		return publicFailureProjection(s.RequestID)
	}
	raw, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorRules)
	if err != nil {
		return publicFailureProjection(s.RequestID)
	}
	rules, err := dbmodel.ParseUpstreamErrorRules(raw)
	if err != nil {
		return publicFailureProjection(s.RequestID)
	}
	if rules == nil {
		// An existing operator-authored, public literal. Never expand templates.
		msg, err := op.SettingGetString(dbmodel.SettingKeyUpstreamErrorCustom)
		if err != nil {
			return publicFailureProjection(s.RequestID)
		}
		return publicRuleResult(publicFailureStatus, msg, s)
	}
	if len(rules) != 0 {
		// Match only the bounded, structured provider message, never the raw
		// envelope (which can include echoed prompts or unrelated metadata).
		var msg string
		if body := up.Body(); len(body) <= upstreamErrorBodyLimit {
			msg = extractUpstreamErrorMessage([]byte(body))
		}
		lower := strings.ToLower(msg)
		for _, r := range rules {
			if (r.Status != 0 && r.Status != up.statusCode) || (r.Keyword != "" && !strings.Contains(lower, r.Keyword)) {
				continue
			}
			out := r.Message
			if r.Redacted {
				// Arbitrary free text cannot be reliably stripped of tenant data.
				// Pass only an exact public phrase; never splice supplier substrings.
				switch strings.ToLower(strings.TrimSpace(msg)) {
				case "too many requests", "rate limit exceeded", "temporarily unavailable", "service unavailable",
					"internal server error", "bad gateway", "gateway timeout", "server overloaded":
					out = strings.TrimSpace(msg)
				default:
					out = http.StatusText(r.ResponseStatus)
				}
				if out == "" {
					out = "Request failed."
				}
			}
			return publicRuleResult(r.ResponseStatus, out, s)
		}
	}
	return publicFailureProjection(s.RequestID)
}

func publicRuleResult(status int, msg string, s clientErrorScope) (int, string, string, string) {
	msg = strings.TrimSpace(msg)
	if msg == "" || len(msg) > 512 || clientCredential.MatchString(msg) || clientNetwork.MatchString(msg) ||
		clientVendor.MatchString(msg) || clientSafeUpstreamMessage(msg, s.Secrets...) != msg {
		return publicFailureProjection(s.RequestID)
	}
	// A private route label or other altered text is not a public template.
	if clean, ok := sanitizeClientErrorText(msg, s); !ok || clean != msg {
		return publicFailureProjection(s.RequestID)
	}
	if s.RequestID != "" {
		msg += " (request id: " + s.RequestID + ")"
	}
	typ := "server_error"
	if status < 500 {
		typ = "invalid_request_error"
	}
	if status == http.StatusTooManyRequests {
		typ = "rate_limit_error"
	}
	return status, typ, "custom_upstream_error", msg
}
