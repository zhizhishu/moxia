package task

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 回归：类型 7/8/9 只服务各自端点，没有模型清单端点。存了 auto_sync=true 也不许
// 让启动/定时同步去打上游——更不许因为取不到清单就把 selected/discovered 模型
// 列表清空。手动刷新是另一条路径（helper.FetchModels），它允许尝试并回报上游
// HTTP 错误。
func TestSyncModelsSkipsAutomaticSyncForSystemOneChannel(t *testing.T) {
	cases := []struct {
		name     string
		typ      outbound.OutboundType
		baseTail string
	}{
		{"systemone", outbound.OutboundTypeSystemOne, "/v1/systemone"},
		{"openai decisions", outbound.OutboundTypeOpenAIDecisions, "/v1/decisions"},
		{"openai moderation", outbound.OutboundTypeOpenAIModeration, "/v1/moderations"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupPriceKeepDB(t)
			var modelListRequests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The sync itself never measures base-url delay, but be explicit: HEAD is
				// not a model-list request.
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusOK)
					return
				}
				modelListRequests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"upstream-only-model"}]}`))
			}))
			t.Cleanup(upstream.Close)

			channel := model.Channel{
				Name:             "dedicated-auto-sync",
				Type:             tc.typ,
				Enabled:          true,
				AutoSync:         true,
				BaseUrls:         []model.BaseUrl{{URL: upstream.URL + tc.baseTail}},
				Keys:             []model.ChannelKey{{Enabled: true, ChannelKey: "sk-sync"}},
				SelectedModels:   []string{"dedicated-1"},
				DiscoveredModels: []string{"dedicated-1-preview"},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}

			for i := 0; i < 3; i++ { // startup run, a scheduled run, the admin's 同步 button
				SyncModelsTask()
			}
			if got := modelListRequests.Load(); got != 0 {
				t.Fatalf("automatic sync must not fetch a model list for a type-%d channel, got %d request(s)", tc.typ, got)
			}

			saved, err := op.ChannelGet(channel.ID, ctx)
			if err != nil {
				t.Fatalf("read back channel: %v", err)
			}
			if len(saved.DiscoveredModels) != 1 || saved.DiscoveredModels[0] != "dedicated-1-preview" {
				t.Fatalf("a skipped sync must preserve discovered models, got %#v", saved.DiscoveredModels)
			}
			if len(saved.SelectedModels) != 1 || saved.SelectedModels[0] != "dedicated-1" {
				t.Fatalf("a skipped sync must preserve selected models, got %#v", saved.SelectedModels)
			}
			// The placeholder price row for the selected model still appears: the skip only
			// skips the upstream catalog fetch, not the local bookkeeping.
			if !priceRowExists(t, "dedicated-1") {
				t.Fatal("the selected model of a skipped sync must still get a placeholder price row")
			}
			if priceRowExists(t, "upstream-only-model") {
				t.Fatal("a model that was never fetched must not appear in the price table")
			}
		})
	}
}
