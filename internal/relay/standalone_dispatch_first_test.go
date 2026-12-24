package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/client"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// The audit caller executes INSIDE blocksChannel after route selection and
// entrance authentication. Its positive verdict must not override a newer
// authoritative revocation. No sleep or real upstream network is needed.
func TestStandaloneFirstDispatchAfterAudit(t *testing.T) {
	for _, protocol := range []string{"images", "raw"} {
		for _, revoked := range []bool{false, true} {
			name := "valid"
			if revoked {
				name = "revoked"
			}
			t.Run(protocol+"/"+name, func(t *testing.T) {
				ctx, _, key, _, _ := tierRelayFixture(t)
				balancer.ResetChannelGates()
				t.Cleanup(balancer.ResetChannelGates)
				if err := op.RelayLogClear(ctx, nil); err != nil {
					t.Fatal(err)
				}
				proxy := "http://standalone-first-mx13.invalid"
				cl, err := client.GetHTTPClientCustomProxy(proxy)
				if err != nil {
					t.Fatal(err)
				}
				old := cl.Transport
				t.Cleanup(func() { cl.Transport = old })
				ch := model.Channel{
					Name:                  "synthetic-audited-first",
					Type:                  outbound.OutboundTypeOpenAIChat,
					Enabled:               true,
					DisableCircuitBreaker: true,
					Model:                 b2UpstreamModel,
					ModelMapping:          map[string]string{tierRequestModel: b2UpstreamModel},
					BaseUrls:              []model.BaseUrl{{URL: "http://upstream.invalid"}},
					Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "synthetic-first"}},
					Proxy:                 true,
					ChannelProxy:          &proxy,
				}
				if err := op.ChannelCreate(&ch, ctx); err != nil {
					t.Fatal(err)
				}
				seedB2PlanRoute(t, ctx, tierRequestModel, b2UpstreamModel, ch)
				auditCalls, businessCalls := 0, 0
				cl.Transport = replayTestTransport(func(req *http.Request) (*http.Response, error) {
					businessCalls++
					defer req.Body.Close()
					var sent struct{ Model string }
					if err := json.NewDecoder(req.Body).Decode(&sent); err != nil || sent.Model != b2UpstreamModel {
						t.Errorf("expected actual wire model %q, got %q (%v)", b2UpstreamModel, sent.Model, err)
					}
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					if protocol == "images" {
						_, _ = rec.WriteString(`{"created":1,"data":[{"b64_json":"AQID"}]}`)
					} else {
						_, _ = rec.WriteString(`{"results":[]}`)
					}
					return rec.Result(), nil
				})
				cfg := auditHookConfig(requestaudit.Rule{
					ID: "mx13-first", Name: "mx13-first", Enabled: true, Instructions: "Rate fixture.",
					Action: requestaudit.ActionBlock, Threshold: 0.8,
				})
				cfg.ChannelID = addAuditRelayChannel(t, "http://audit.invalid", cfg.Model, 1).ID
				cfg.OpenAI = nil
				raw, err := json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				setIdleSetting(t, model.SettingKeyRequestAudit, string(raw))
				useAuditHookMocks(t, func(_ context.Context, _ requestaudit.SampleContext, questions []requestaudit.Question) (map[string]float64, bool, error) {
					auditCalls++
					if revoked {
						tx := db.GetDB().WithContext(ctx).Model(&model.APIKey{}).Where("id = ?", key.ID).Update("enabled", false)
						if tx.Error != nil || tx.RowsAffected != 1 {
							t.Errorf("fixture revocation: %v rows=%d", tx.Error, tx.RowsAffected)
						}
					}
					scores := make(map[string]float64, len(questions))
					for _, q := range questions {
						scores[q.RuleID] = 0.1
					}
					return scores, true, nil
				}, nil)
				path := "/images/generations"
				handler := func(c *gin.Context) { ImagesHandler("/images/generations", c) }
				if protocol == "raw" {
					path = "/rerank"
					handler = func(c *gin.Context) { RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c) }
				}
				router := requestLimitGateRouter(path, handler)
				rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1"+path, key.APIKey, "",
					`{"model":"`+tierRequestModel+`","prompt":"audit fixture","query":"audit fixture","documents":["one"]}`)
				wantCalls, wantStatus := 1, http.StatusOK
				if revoked {
					wantCalls, wantStatus = 0, http.StatusServiceUnavailable
				}
				if auditCalls != 1 || businessCalls != wantCalls || rec.Code != wantStatus || balancer.ChannelGateCurrentRPM(ch.ID) != wantCalls {
					t.Fatalf("audit/business/RPM/status=%d/%d/%d/%d; want 1/%d/%d/%d; body=%s",
						auditCalls, businessCalls, balancer.ChannelGateCurrentRPM(ch.ID), rec.Code, wantCalls, wantCalls, wantStatus, rec.Body)
				}
				if revoked {
					id := rec.Header().Get(requestIDHeaderOpenAI)
					if id == "" || !strings.Contains(rec.Body.String(), publicFailureCode) {
						t.Fatal("missing public denial receipt")
					}
					rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
					if err != nil || len(rows) != 1 || rows[0].ErrorCode != errRescuePlanRevoked.code ||
						len(rows[0].Attempts) != 1 || rows[0].Attempts[0].Status != model.AttemptSkipped {
						t.Fatalf("expected one skipped dispatch, rows=%d err=%v", len(rows), err)
					}
				}
			})
		}
	}
}

// Both parsers must reject a file-named model regardless of order, before
// outbound selection. The healthy scalar/default cases prove no blanket ban
// on multipart requests (including an endpoint whose wire omits model).
func TestStandaloneMultipartModelMustBeScalar(t *testing.T) {
	for _, protocol := range []string{"images", "raw"} {
		for _, kind := range []string{"file", "file_then_scalar", "scalar_then_file", "scalar", "default"} {
			if protocol == "images" && kind == "default" {
				continue // Images requires model; only Raw has a default.
			}
			t.Run(protocol+"/"+kind, func(t *testing.T) {
				ctx, _, key, _, _ := tierRelayFixture(t)
				balancer.ResetChannelGates()
				t.Cleanup(balancer.ResetChannelGates)
				proxy := "http://standalone-multipart-mx13.invalid"
				cl, err := client.GetHTTPClientCustomProxy(proxy)
				if err != nil {
					t.Fatal(err)
				}
				old := cl.Transport
				t.Cleanup(func() { cl.Transport = old })
				ch := model.Channel{
					Name:                  "synthetic-multipart",
					Type:                  outbound.OutboundTypeOpenAIChat,
					Enabled:               true,
					DisableCircuitBreaker: true,
					Model:                 tierRequestModel,
					BaseUrls:              []model.BaseUrl{{URL: "http://upstream.invalid"}},
					Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "synthetic-multipart"}},
					Proxy:                 true,
					ChannelProxy:          &proxy,
				}
				if err := op.ChannelCreate(&ch, ctx); err != nil {
					t.Fatal(err)
				}
				seedB2PlanRoute(t, ctx, tierRequestModel, tierRequestModel, ch)
				calls := 0
				cl.Transport = replayTestTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					defer req.Body.Close()
					if err := req.ParseMultipartForm(1 << 20); err != nil {
						t.Errorf("wire body: %v", err)
					} else {
						defer req.MultipartForm.RemoveAll()
						want := tierRequestModel
						if kind == "default" {
							want = ""
						}
						if req.FormValue("model") != want || len(req.MultipartForm.File["model"]) != 0 {
							t.Error("unexpected wire model part")
						}
					}
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					if protocol == "images" {
						_, _ = rec.WriteString(`{"created":1,"data":[{"b64_json":"AQID"}]}`)
					} else {
						_, _ = rec.WriteString(`{"text":"synthetic"}`)
					}
					return rec.Result(), nil
				})
				var body bytes.Buffer
				form := multipart.NewWriter(&body)
				scalar := func() {
					t.Helper()
					if err := form.WriteField("model", tierRequestModel); err != nil {
						t.Fatal(err)
					}
				}
				file := func() {
					t.Helper()
					part, err := form.CreateFormFile("model", "fixture.txt")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := io.WriteString(part, tierRequestModel); err != nil {
						t.Fatal(err)
					}
				}
				switch kind {
				case "file":
					file()
				case "file_then_scalar":
					file()
					scalar()
				case "scalar_then_file":
					scalar()
					file()
				case "scalar":
					scalar()
				}
				if err := form.WriteField("prompt", "fixture"); err != nil {
					t.Fatal(err)
				}
				if err := form.Close(); err != nil {
					t.Fatal(err)
				}
				path := "/images/edits"
				handler := func(c *gin.Context) { ImagesHandler("/images/edits", c) }
				if protocol == "raw" {
					path = "/audio/transcriptions"
					handler = func(c *gin.Context) {
						RawProtocolHandler(RawProtocolOptions{Endpoint: path, Name: "audio_transcriptions", DefaultModel: tierRequestModel}, c)
					}
				}
				req := httptest.NewRequest(http.MethodPost, "/v1"+path, &body)
				req.Header.Set("Authorization", "Bearer "+key.APIKey)
				req.Header.Set("Content-Type", form.FormDataContentType())
				rec := httptest.NewRecorder()
				requestLimitGateRouter(path, handler).ServeHTTP(rec, req)
				wantCalls, wantStatus := 0, http.StatusBadRequest
				if kind == "scalar" || kind == "default" {
					wantCalls, wantStatus = 1, http.StatusOK
				}
				if calls != wantCalls || balancer.ChannelGateCurrentRPM(ch.ID) != wantCalls || rec.Code != wantStatus {
					t.Fatalf("business/RPM/status=%d/%d/%d; want %d/%d/%d; body=%s",
						calls, balancer.ChannelGateCurrentRPM(ch.ID), rec.Code, wantCalls, wantCalls, wantStatus, rec.Body)
				}
			})
		}
	}
}
