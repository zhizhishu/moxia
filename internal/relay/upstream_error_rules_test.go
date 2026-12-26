package relay

import (
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

func TestPublicSupplierRuleOrderAndBoundaries(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, "custom_message")
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorRules, `[
		{"status":429,"keyword":"BUSY","response_status":502,"message":"Come back soon."},
		{"status":429,"response_status":429,"redacted":true},
		{"keyword":"maintenance","response_status":503,"message":"Under maintenance."}
	]`)
	scope := clientErrorScope{RequestModel: "public", RequestID: "17"}
	for _, tc := range []struct {
		name, body string
		up, target int
		code, text string
	}{
		{"first matching rule", `{"error":{"message":"Busy: private account record"}}`, 429, 502, "custom_upstream_error", "Come back soon."},
		{"case-independent keyword", `{"error":{"message":"MAINTENANCE"}}`, 500, 503, "custom_upstream_error", "Under maintenance."},
		{"safe public phrase", `{"error":{"message":"rate limit exceeded"}}`, 429, 429, "custom_upstream_error", "rate limit exceeded"},
		{"arbitrary tenant text", `{"error":{"message":"Another customer has a blue bicycle."}}`, 429, 429, "custom_upstream_error", "Too Many Requests"},
		{"not a message", `{"prompt":"busy","error":{"message":"private note"}}`, 429, 429, "custom_upstream_error", "Too Many Requests"},
		{"status and keyword both required", `{"error":{"message":"busy"}}`, 500, 503, publicFailureCode, publicFailureMessage},
		{"no match", "private diagnostic", 401, 503, publicFailureCode, publicFailureMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstreamError(tc.up, []byte(tc.body))
			status, _, code, message := relayErrorResponseFor(up, scope)
			if status != tc.target || code != tc.code || message != tc.text+" (request id: 17)" {
				t.Fatalf("unexpected public result: %d %q %q", status, code, message)
			}
			if up.statusCode != tc.up || up.Body() != tc.body {
				t.Fatal("projection changed original evidence")
			}
		})
	}
	up := newUpstreamError(429, []byte(`{"message":"busy"}`))
	local := &localRelayError{status: 503, code: "moxia_rescue_revoked", cause: up}
	if status, _, code, _ := relayErrorResponseFor(local, scope); status != 503 || code != publicFailureCode {
		t.Fatal("supplier rule overrode a local authorization decision")
	}
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorRules, "[]")
	if status, _, code, _ := relayErrorResponseFor(up, scope); status != 503 || code != publicFailureCode {
		t.Fatal("explicit empty rules incorrectly used the old custom message")
	}
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorRules, `[{"status":429,"response_status":429,"message":"see https://example.invalid"}]`)
	if status, _, code, _ := relayErrorResponseFor(up, scope); status != 503 || code != publicFailureCode {
		t.Fatal("unsafe custom literal did not fail closed")
	}
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorRules, `[{"status":429,"response_status":429,"message":"Try later."}]`)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, "unified")
	if status, _, code, _ := relayErrorResponseFor(up, scope); status != 503 || code != publicFailureCode {
		t.Fatal("inactive rules changed unified mode")
	}
}
