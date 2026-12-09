package channel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func setupPostProcessDB(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	return context.Background()
}

// modelsRecordingUpstream answers model-list GETs with a fixed catalog and records
// how many of them arrived. HEAD (base-url delay measurement) is not a model-list
// request and is answered without counting.
func modelsRecordingUpstream(t *testing.T, counter *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		counter.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-a"},{"id":"model-b"}]}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// 回归：保存后的自动同步（PostProcess）同样不许为类型 7/8/9 渠道拉模型
// 清单——它们只服务各自端点。列表与选中项必须原样保留。
func TestPostProcessSkipsAutoSyncForSystemOneChannel(t *testing.T) {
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
			ctx := setupPostProcessDB(t)
			var requests atomic.Int32
			upstream := modelsRecordingUpstream(t, &requests)

			channel := model.Channel{
				Name:             "dedicated-post-save",
				Type:             tc.typ,
				Enabled:          true,
				AutoSync:         true,
				BaseUrls:         []model.BaseUrl{{URL: upstream.URL + tc.baseTail}},
				Keys:             []model.ChannelKey{{Enabled: true, ChannelKey: "sk-post-save"}},
				SelectedModels:   []string{"dedicated-1"},
				DiscoveredModels: []string{"dedicated-1-preview"},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}

			PostProcess(ctx, &channel)

			if got := requests.Load(); got != 0 {
				t.Fatalf("the post-save sync must not fetch a model list for a type-%d channel, got %d request(s)", tc.typ, got)
			}
			saved, err := op.ChannelGet(channel.ID, ctx)
			if err != nil {
				t.Fatalf("read back channel: %v", err)
			}
			if len(saved.DiscoveredModels) != 1 || saved.DiscoveredModels[0] != "dedicated-1-preview" {
				t.Fatalf("a skipped post-save sync must preserve discovered models, got %#v", saved.DiscoveredModels)
			}
			if len(saved.SelectedModels) != 1 || saved.SelectedModels[0] != "dedicated-1" {
				t.Fatalf("a skipped post-save sync must preserve selected models, got %#v", saved.SelectedModels)
			}
		})
	}
}

// 同一个钩子对普通 auto_sync 渠道必须照旧生效——跳过规则不能扩大成"谁都不同步"。
func TestPostProcessStillSyncsOrdinaryAutoSyncChannel(t *testing.T) {
	ctx := setupPostProcessDB(t)
	var requests atomic.Int32
	upstream := modelsRecordingUpstream(t, &requests)

	channel := model.Channel{
		Name:           "ordinary-post-save",
		Type:           outbound.OutboundTypeOpenAIChat,
		Enabled:        true,
		AutoSync:       true,
		BaseUrls:       []model.BaseUrl{{URL: upstream.URL + "/v1"}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "sk-post-save"}},
		SelectedModels: []string{"model-a"},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	PostProcess(ctx, &channel)

	if got := requests.Load(); got != 1 {
		t.Fatalf("an ordinary auto-sync channel must still be synced once, got %d request(s)", got)
	}
	saved, err := op.ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("read back channel: %v", err)
	}
	if len(saved.DiscoveredModels) != 2 || saved.DiscoveredModels[0] != "model-a" || saved.DiscoveredModels[1] != "model-b" {
		t.Fatalf("discovered models = %#v, want the fetched catalog", saved.DiscoveredModels)
	}
	if len(saved.SelectedModels) != 1 || saved.SelectedModels[0] != "model-a" {
		t.Fatalf("selected models = %#v, want the selection untouched", saved.SelectedModels)
	}
}
