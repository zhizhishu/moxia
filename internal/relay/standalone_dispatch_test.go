package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/client"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Real middleware and handlers, in-memory upstream. Mutate only the synthetic
// primary DB after the first receipt; the selected keys and route remain stale.
func TestStandaloneRedispatchAtSendBoundary(t *testing.T) {
	for _, protocol := range []string{"images", "gemini", "raw"} {
		for _, mutation := range []string{"revoke_actor", "remove_target", "rotate_outbound", "unchanged"} {
			t.Run(protocol+"/"+mutation, func(t *testing.T) {
				ctx, _, key, _, _ := tierRelayFixture(t)
				balancer.ResetChannelGates()
				t.Cleanup(balancer.ResetChannelGates)
				if err := op.RelayLogClear(ctx, nil); err != nil {
					t.Fatal(err)
				}
				proxy := "http://standalone-mx13.invalid"
				cl, err := client.GetHTTPClientCustomProxy(proxy)
				if err != nil {
					t.Fatal(err)
				}
				old := cl.Transport
				t.Cleanup(func() { cl.Transport = old })
				ch := model.Channel{
					Name: "synthetic-standalone", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
					Model: b2UpstreamModel, ModelMapping: map[string]string{tierRequestModel: b2UpstreamModel},
					BaseUrls: []model.BaseUrl{{URL: "http://upstream.invalid"}},
					Proxy:    true, ChannelProxy: &proxy, DisableCircuitBreaker: true,
					Keys: []model.ChannelKey{
						{Enabled: true, ChannelKey: "synthetic-first"}, {Enabled: true, ChannelKey: "synthetic-next"},
					},
				}
				if protocol == "gemini" {
					ch.Type = outbound.OutboundTypeGemini
				}
				if err := op.ChannelCreate(&ch, ctx); err != nil {
					t.Fatal(err)
				}
				seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
				hits := 0
				cl.Transport = replayTestTransport(func(req *http.Request) (*http.Response, error) {
					hits++
					defer req.Body.Close()
					if protocol == "gemini" {
						if !strings.Contains(req.URL.Path, b2UpstreamModel+":generateContent") || req.URL.Query().Get("key") == "" {
							t.Error("missing synthetic Gemini target or credential")
						}
					} else {
						var payload struct{ Model string }
						if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.Model != b2UpstreamModel {
							t.Errorf("actual wire model %q: %v", payload.Model, err)
						}
					}
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					if hits == 1 {
						tx := db.GetDB().WithContext(ctx)
						switch mutation {
						case "revoke_actor":
							tx = tx.Model(&model.APIKey{}).Where("id = ?", key.ID).Update("enabled", false)
						case "remove_target":
							tx = tx.Model(&model.AccessRouteTarget{}).Where("channel_id = ?", ch.ID).Update("enabled", false)
						case "rotate_outbound":
							tx = tx.Model(&model.ChannelKey{}).Where("channel_id = ?", ch.ID).Update("channel_key", "synthetic-rotated")
						}
						if tx.Error != nil || (mutation != "unchanged" && tx.RowsAffected == 0) {
							t.Errorf("fixture update: rows=%d err=%v", tx.RowsAffected, tx.Error)
						}
						rec.WriteHeader(http.StatusTooManyRequests)
						_, _ = rec.WriteString(`{"error":{"message":"temporarily busy"}}`)
					} else {
						success := map[string]string{
							"raw":    `{"results":[]}`,
							"images": `{"created":1,"data":[{"b64_json":"AQID"}]}`,
							"gemini": `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AQID"}}]}}]}`,
						}
						_, _ = rec.WriteString(success[protocol])
					}
					return rec.Result(), nil
				})
				path := "/images/generations"
				handler := func(c *gin.Context) { ImagesHandler("/images/generations", c) }
				if protocol == "raw" {
					path = "/rerank"
					handler = func(c *gin.Context) { RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c) }
				}
				router := requestLimitGateRouter(path, handler)
				rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1"+path, key.APIKey, "",
					`{"model":"`+tierRequestModel+`","prompt":"synthetic","query":"synthetic","documents":["one"]}`)
				wantHits, wantStatus := 1, http.StatusServiceUnavailable
				if mutation == "unchanged" {
					wantHits, wantStatus = 2, http.StatusOK
				}
				if hits != wantHits || rec.Code != wantStatus || balancer.ChannelGateCurrentRPM(ch.ID) != wantHits {
					t.Fatalf("hits/status/RPM = %d/%d/%d; want %d/%d/%d", hits, rec.Code, balancer.ChannelGateCurrentRPM(ch.ID), wantHits, wantStatus, wantHits)
				}
				if mutation == "unchanged" {
					return
				}
				id := rec.Header().Get(requestIDHeaderOpenAI)
				wire := rec.Body.String()
				if id == "" || !strings.Contains(wire, publicFailureCode) || !strings.Contains(wire, id) || strings.Contains(wire, "revoked") {
					t.Fatalf("wrong public denial: %s", wire)
				}
				rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
				if err != nil || len(rows) != 1 || strconv.FormatInt(rows[0].ID, 10) != id ||
					rows[0].ErrorCode != errRescuePlanRevoked.code || len(rows[0].Attempts) != 2 ||
					rows[0].Attempts[1].Status != model.AttemptSkipped || rows[0].Attempts[1].HTTPStatus != 0 {
					t.Fatalf("wrong admin receipt for %s, rows=%d err=%v", id, len(rows), err)
				}
			})
		}
	}
}
