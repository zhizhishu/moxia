package relay

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Task 2: a dispatched attempt that times out waiting for response headers must
// keep its real attempt number; local pre-send rejections still stay at 0.
func TestWave3V3ArchiveAttemptHeaderTimeoutProvesDispatch(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want bool
	}{
		{"header_timeout", "upstream did not send response headers within 1s", true},
		{"stream_timeout", "upstream stream timed out waiting for SSE event (1s)", true},
		{"first_token_timeout", "first token timeout (1s)", true},
		{"transport_send_error", "failed to send request: dial tcp 127.0.0.1:9: connect: connection refused", true},
		{"local_url_error", "failed to build raw protocol url: invalid url", false},
		{"local_client_error", "failed to get http client: invalid proxy", false},
		{"local_validation_400", "local 400: invalid request body", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := dbmodel.ChannelAttempt{
				ChannelID: 1, AttemptNum: 1, Status: dbmodel.AttemptFailed,
				HTTPStatus: 0, Msg: tc.msg,
			}
			if got := archiveAttemptProvesDispatch(a); got != tc.want {
				t.Fatalf("archiveAttemptProvesDispatch(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}

	// Race all-failed rows carry an explicit attempt candidate but the parent
	// RelayMetrics never observed dispatch, so archiveAttemptForLog confirms it
	// through the recorded attempt message.
	l := &upstreamBodyLog{}
	l.archive = archiveCaptureMeta{
		policy: op.ArchivePolicySnapshot(), logID: 12345, snapshotted: true,
		dispatchChecked: true, dispatched: false, attempt: 1,
	}
	relayLog := &dbmodel.RelayLog{Attempts: []dbmodel.ChannelAttempt{{
		ChannelID: 1, AttemptNum: 1, Status: dbmodel.AttemptFailed,
		Msg: "upstream did not send response headers within 1s",
	}}}
	if got := archiveAttemptForLog(l, relayLog); got != 1 {
		t.Fatalf("header-timeout attachment attempt = %d, want 1", got)
	}

	localOnly := &dbmodel.RelayLog{Attempts: []dbmodel.ChannelAttempt{{
		ChannelID: 1, AttemptNum: 1, Status: dbmodel.AttemptFailed,
		Msg: "failed to get http client: invalid proxy",
	}}}
	if got := archiveAttemptForLog(l, localOnly); got != 0 {
		t.Fatalf("local pre-send attachment attempt = %d, want 0", got)
	}
}

// Task 2 end-to-end: an all-failed race where every contender timed out waiting
// for response headers must not archive its attachments at attempt 0.
func TestWave3V3ArchiveRaceAllFailedHeaderTimeoutKeepsAttempt(t *testing.T) {
	ctx := setupArchiveRelay(t)
	enableArchive(t)
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyUpstreamHeaderTimeoutSec, "1"); err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		upstream.Close()
	})

	const modelName = "wave3-v3-race-header-timeout"
	for i, name := range []string{"v3-race-timeout-a", "v3-race-timeout-b"} {
		ch := dbmodel.Channel{
			Name: name, Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
			BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
			Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "sk-" + name}},
			Model:    modelName, Priority: 1, RaceMode: true, RaceKeyConcurrency: 2,
			DisableCircuitBreaker: true,
		}
		if err := op.ChannelCreate(&ch, ctx); err != nil {
			t.Fatalf("create race channel %d: %v", i, err)
		}
	}

	img := fakeImage(t, 2048)
	rec, c := archiveChatRequest(t, modelName, b64(img))
	Handler(inbound.InboundTypeOpenAIChat, c)
	if rec.Code == http.StatusOK {
		t.Fatalf("silent race unexpectedly succeeded: %s", rec.Body.String())
	}
	archiveWaitAll(t)
	if err := op.RelayLogSaveDBTask(ctx); err != nil {
		t.Fatal(err)
	}
	logs := logsByModel(t, modelName)
	if len(logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(logs))
	}
	if len(logs[0].Attempts) < 2 {
		t.Fatalf("expected all race contenders to fail, got attempts=%+v", logs[0].Attempts)
	}
	view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append(append(append([]dbmodel.RelayLogAttachment{}, view.Saved...), view.Pending...), view.Omitted...), view.Unavailable...)
	if len(all) == 0 {
		t.Fatalf("race header timeout lost archive attachments: attempts=%+v", logs[0].Attempts)
	}
	dispatchedAttempts := map[int]bool{}
	for _, a := range logs[0].Attempts {
		if a.AttemptNum > 0 && dbmodel.RelayLogCountedChannelAttempt(a) {
			dispatchedAttempts[a.AttemptNum] = true
		}
	}
	for _, a := range all {
		if a.Attempt <= 0 || !dispatchedAttempts[a.Attempt] {
			t.Fatalf("race header timeout attachment attempt=%d, want one of dispatched attempts %v (all=%+v)", a.Attempt, dispatchedAttempts, logs[0].Attempts)
		}
	}
}

// Task 3: a later raw attempt rejected locally before beginStandaloneSend must
// not overwrite the body/archive snapshot captured by an earlier dispatched
// attempt.
func TestWave3V3RawLocalRejectPreservesPriorDispatchedBody(t *testing.T) {
	for _, kind := range []string{"json", "multipart"} {
		t.Run(kind, func(t *testing.T) {
			ctx := setupArchiveRelay(t)
			enableArchive(t)
			if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
				t.Fatal(err)
			}
			key, user := seedRelayTestPrincipal(t)

			const (
				requestModel = "wave3-v3-raw-preserve-model"
				firstModel   = "wave3-v3-raw-first-upstream"
				secondModel  = "wave3-v3-raw-second-upstream"
			)
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = io.ReadAll(r.Body)
				if err := db.GetDB().WithContext(ctx).Model(&dbmodel.APIKey{}).
					Where("id = ?", key.ID).Update("enabled", false).Error; err != nil {
					t.Errorf("revoke API key after first dispatch: %v", err)
				}
				http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
			}))
			t.Cleanup(upstream.Close)

			for i, spec := range []struct {
				name, upstreamModel, keyMaterial string
				priority                         int
			}{
				{"wave3-v3-raw-first", firstModel, "sk-wave3-v3-raw-first", 1},
				{"wave3-v3-raw-second", secondModel, "sk-wave3-v3-raw-second", 2},
			} {
				ch := dbmodel.Channel{
					Name: spec.name, Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
					BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
					Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: spec.keyMaterial}},
					Model:    spec.upstreamModel,
					ModelMapping: map[string]string{
						requestModel: spec.upstreamModel,
					},
					Priority: spec.priority, DisableCircuitBreaker: true,
				}
				if err := op.ChannelCreate(&ch, ctx); err != nil {
					t.Fatalf("create raw channel %d: %v", i, err)
				}
			}

			img := fakeImage(t, 2048)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			var req *http.Request
			if kind == "json" {
				body := `{"model":"` + requestModel + `","query":"hi","documents":["a"],"image":"data:image/png;base64,` + b64(img) + `"}`
				req = httptest.NewRequest(http.MethodPost, "/v1/rerank", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
			} else {
				var body bytes.Buffer
				mw := multipart.NewWriter(&body)
				_ = mw.WriteField("model", requestModel)
				_ = mw.WriteField("query", "hi")
				h := make(map[string][]string)
				h["Content-Disposition"] = []string{`form-data; name="image"; filename="in.png"`}
				h["Content-Type"] = []string{"image/png"}
				part, err := mw.CreatePart(h)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = part.Write(img)
				if err := mw.Close(); err != nil {
					t.Fatal(err)
				}
				req = httptest.NewRequest(http.MethodPost, "/v1/rerank", &body)
				req.Header.Set("Content-Type", mw.FormDataContentType())
			}
			c.Request = req
			c.Set("api_key_id", key.ID)
			c.Set("user_id", user.ID)
			c.Set("request_ip", "127.0.0.1")

			RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
			if rec.Code == http.StatusOK {
				t.Fatalf("raw request unexpectedly succeeded: %s", rec.Body.String())
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("upstream hits = %d, want 1 (second attempt must fail at local dispatch gate)", got)
			}
			archiveWaitAll(t)
			if err := op.RelayLogSaveDBTask(ctx); err != nil {
				t.Fatal(err)
			}
			logs := logsByModel(t, requestModel)
			if len(logs) != 1 {
				t.Fatalf("logs = %d, want 1", len(logs))
			}
			if len(logs[0].Attempts) < 2 {
				t.Fatalf("expected dispatched failure + local skipped attempt, got %+v", logs[0].Attempts)
			}
			last := logs[0].Attempts[len(logs[0].Attempts)-1]
			if last.Status != dbmodel.AttemptSkipped {
				t.Fatalf("second attempt was not locally skipped: %+v", logs[0].Attempts)
			}
			loggedBody := logs[0].UpstreamRequestBody
			if !strings.Contains(loggedBody, firstModel) {
				t.Fatalf("prior dispatched body snapshot lost (want %q): %.400s", firstModel, loggedBody)
			}
			if strings.Contains(loggedBody, secondModel) {
				t.Fatalf("locally rejected attempt overwrote body snapshot with %q: %.400s", secondModel, loggedBody)
			}
			view, err := op.RelayLogAttachmentList(ctx, logs[0].ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			assertArchiveAttachmentAttempt(t, view, 1, sha(img))
		})
	}
}
