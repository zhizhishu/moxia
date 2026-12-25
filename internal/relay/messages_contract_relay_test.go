package relay

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestMessagesContractNewVersionRejectsSamplingDefaultsWithZeroDispatch(t *testing.T) {
	cases := []struct {
		name  string
		extra string
	}{
		{"temperature_default", `"temperature":1,`},
		{"top_p_default", `"top_p":1,`},
		{"top_k_default", `"top_k":0,`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
			createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
			body := `{"model":"claude-opus-5-5","max_tokens":16,` + tc.extra + `"messages":[{"role":"user","content":"hi"}]}`
			rec := doMessagesD4Request(t, body, map[string]string{"Anthropic-Version": "2026-10-21"})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			if upstream.hitCount() != 0 {
				t.Fatalf("forbidden sampling request was dispatched %d time(s)", upstream.hitCount())
			}
			if !strings.Contains(rec.Body.String(), "not allowed under Anthropic API version 2026-10-21") {
				t.Fatalf("local error body missing contract reason: %s", rec.Body.String())
			}
		})
	}
}

func TestMessagesContractLegacyCompatibleAndNewVersionNotDowngraded(t *testing.T) {
	t.Run("legacy_version_accepts_sampling", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		body := `{"model":"claude-opus-5-5","max_tokens":16,"temperature":0.5,"messages":[{"role":"user","content":"hi"}]}`
		rec := doMessagesD4Request(t, body, map[string]string{"Anthropic-Version": "2023-06-01"})
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 || !strings.Contains(string(shots[0].body), `"temperature":0.5`) {
			t.Fatalf("legacy sampling field not forwarded: %v", shots)
		}
		if got := shots[0].header.Get("Anthropic-Version"); got != "2023-06-01" {
			t.Fatalf("legacy upstream version=%q", got)
		}
	})

	t.Run("new_version_clean_request_not_downgraded", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		body := `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
		rec := doMessagesD4Request(t, body, map[string]string{"Anthropic-Version": "2026-10-21"})
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		shots := upstream.captured()
		if len(shots) != 1 {
			t.Fatalf("upstream calls=%d", len(shots))
		}
		if got := shots[0].header.Get("Anthropic-Version"); got != "2026-10-21" {
			t.Fatalf("new contract version downgraded to %q", got)
		}
	})
}
