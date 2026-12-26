package errorjudge

import (
	"net/http"
	"strings"
	"time"
)

func authStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

func authQuarantine() Decision {
	return Decision{Category: CategoryAuth, Retry: RetryNextKey, KeyEffect: EffectCooldownKey,
		ChannelEffect: EffectNone, Cooldown: 15 * time.Minute, RuleID: "auth.key_quarantine",
		Reason: "try an authorized alternative; the rejected credential cannot be rescued"}
}

// A key failure can change the candidate, never start a timed rescue. A
// permission/account/policy refusal is not permission to try another identity.
//
// Every upstream 401 is a refusal of the credential this attempt presented
// ("Incorrect API key provided: ...", invalid/expired/revoked key, a disabled
// account, or a bare 401), so the rejected key/generation is quarantined and the
// sweep moves on to any remaining healthy backup key or candidate channel. Only
// when no healthy candidate remains does the request end (unified 503).
// A 403 is not blindly a bad key: policy, permission, model and rate-limit
// refusals keep their own classification, and only a 403 that identifies
// authentication separately rotates.
func authDecision(ev Evidence, code, typ, text string) Decision {
	stop := Decision{Category: CategoryClientError, Retry: RetryNone, KeyEffect: EffectNone,
		ChannelEffect: EffectNone, RuleID: "auth.scope_denied", Reason: "upstream access not granted"}
	if ev.ExplicitClientRejection {
		return stop
	}
	if ev.StatusCode == http.StatusUnauthorized {
		d := authQuarantine()
		if containsAny(text, "account is not active", "account suspended", "account deactivated", "account disabled") {
			d.KeyEffect = EffectDisableKey // preserve the existing explicit dead-account action
		}
		return d
	}
	if containsAny(text, "account is not active", "account suspended", "account deactivated", "account disabled") {
		return stop
	}
	if containsAny(text, "permission", "insufficient_scope", "policy", "country", "region", "suspend",
		"banned", "access denied", "access_denied", "not entitled", "not allowed", "organization disabled") {
		return stop
	}
	identified := false
	for _, field := range []string{code, typ} {
		switch field {
		case "invalid_api_key", "expired_api_key", "invalid_token", "expired_token", "token_expired":
			identified = true
		case "", "authentication_error", "invalid_request_error", "unauthorized":
		default:
			return stop
		}
	}
	if !identified {
		message := strings.ToLower(strings.TrimSpace(ev.Message))
		switch message {
		case "invalid api key", "invalid api key.", "invalid x-api-key", "invalid bearer token", "token expired":
			// A 403 must identify authentication separately from its prose.
			if typ != "authentication_error" && code != "authentication_error" {
				return stop
			}
		default:
			return stop
		}
	}
	return authQuarantine()
}
