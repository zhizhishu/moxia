package relay

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// The shaped (cloak auto/always) Claude path must not send a claude-cli
// User-Agent whose version contradicts the cc_version in the outbound body or
// the genuine claude-cli version the client announced.
func TestClaudeFingerprintVersionConsistencyShapedPath(t *testing.T) {
	for _, tc := range []struct {
		name, cloak, system, ua, wantVersion string
	}{
		{"body_cc_version_always", "always", "x-anthropic-billing-header: cc_version=2.1.311.00c; cc_entrypoint=cli;", "", "2.1.311"},
		{"body_cc_version_auto", "auto", "x-anthropic-billing-header: cc_version=2.1.311.00c; cc_entrypoint=cli;", "claude-cli/2.1.300 (external, cli)", "2.1.311"},
		{"inbound_cli_ua_only", "always", "", "claude-cli/2.1.320 (external, cli)", "2.1.320"},
		{"no_client_version_keeps_default", "always", "", "python-requests/2.32", dbmodel.DefaultClaudeCLIVersion},
		{"ordinary_text_cannot_select_version", "always", "describe cc_version=9.9.9.test", "", "2.1.358"},
		{"native_358_suffix", "auto", "x-anthropic-billing-header: cc_version=2.1.358.f49; cc_entrypoint=sdk-cli;", "", "2.1.358"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			up := newMessagesCaptureUpstream(t, messagesAnthropicJSONReply)
			const model = "claude-opus-5-5"
			createMessagesD4Channel(t, up.baseURL(), model, func(ch *dbmodel.Channel) {
				ch.Cloak = dbmodel.ChannelCloak{Mode: tc.cloak}
			})
			system := ""
			if tc.system != "" {
				system = `"system":[{"type":"text","text":"` + tc.system + `"}],`
			}
			body := `{"model":"` + model + `","max_tokens":16,` + system + `"messages":[{"role":"user","content":"hi"}]}`
			headers := map[string]string{}
			if tc.ua != "" {
				headers["User-Agent"] = tc.ua
			}
			rec := doMessagesD4Request(t, body, headers)
			shots := up.captured()
			if rec.Code != http.StatusOK || len(shots) != 1 {
				t.Fatalf("status=%d upstream calls=%d body=%s", rec.Code, len(shots), rec.Body.String())
			}
			if strings.HasPrefix(tc.system, "x-anthropic-billing-header:") && !strings.Contains(string(shots[0].body), tc.system) {
				t.Fatal("original billing block changed")
			}
			got := shots[0].header.Get("User-Agent")
			if !strings.HasPrefix(got, "claude-cli/"+tc.wantVersion+" ") && got != "claude-cli/"+tc.wantVersion {
				t.Fatalf("outbound UA %q does not carry version %s; upstream body=%s", got, tc.wantVersion, shots[0].body)
			}
		})
	}
}
