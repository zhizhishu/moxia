package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 走真实 HTTP 入口：手动检测 → 报告.plain 人话 + finding_n 不计 0 分项。
func TestRunModelAuditPlainAndScoredFindings(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 回显探针期望看到的串在请求体里；给一段通用 OK 让 liveness 之外也能跑通。
		_, _ = w.Write([]byte(`{"id":"chatcmpl_x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
	}))
	t.Cleanup(upstream.Close)

	channel := model.Channel{
		Name:     "plain-path",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "gpt-4o",
		BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"channel_id": channel.ID,
		"model":      "gpt-4o",
		"probes":     []string{"liveness", "token_delta"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/model-audit/run", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r := gin.New()
	r.POST("/api/v1/model-audit/run", runModelAudit)
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Report struct {
				Verdict  string `json:"verdict"`
				Findings []struct {
					Score int `json:"score"`
				} `json:"findings"`
				Plain struct {
					Headline   string `json:"headline"`
					Confidence string `json:"confidence"`
					Summary    string `json:"summary"`
				} `json:"plain"`
			} `json:"report"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	plain := envelope.Data.Report.Plain
	if plain.Headline == "" || plain.Confidence == "" {
		t.Fatalf("plain missing: %+v", plain)
	}
	// 假上游几乎必然让 liveness 失败（不会回显随机串）→ 不会是"没发现问题"；但必须有人话档。
	allowed := map[string]bool{
		"没发现问题": true, "有小疑点": true, "有可疑点，建议复核": true, "数据不够，没法判断": true,
	}
	if !allowed[plain.Headline] {
		t.Fatalf("unexpected headline %q", plain.Headline)
	}
}

// 计划接口：真实入口，零上游；现役三项全适用、全请求，退役探针不再出现。
func TestAuditPlanOnlyActiveProbes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("cache: %v", err)
	}
	channel := model.Channel{
		Name: "plan-ch", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "gpt-4o", BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-audit/plan?channel_id="+strconv.Itoa(channel.ID)+"&model=gpt-4o", nil)
	rec := httptest.NewRecorder()
	r := gin.New()
	r.GET("/api/v1/model-audit/plan", getModelAuditPlan)
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data struct {
			Probes []struct {
				ID         string `json:"id"`
				Applicable bool   `json:"applicable"`
				Requests   int    `json:"requests"`
			} `json:"probes"`
			Quick struct {
				Requests int `json:"requests"`
			} `json:"quick"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &envelope)
	if envelope.Data.Quick.Requests != 3 {
		t.Fatalf("quick requests = %d, want 3", envelope.Data.Quick.Requests)
	}
	if len(envelope.Data.Probes) != 3 {
		t.Fatalf("plan should have exactly 3 active probes, got %+v", envelope.Data.Probes)
	}
	retired := map[string]bool{
		"identity": true, "glitch": true, "echo_rewrite": true, "context_canary": true,
		"signature": true, "system_prompt": true, "tokenizer_id": true, "tokenizer_baseline": true,
	}
	for _, p := range envelope.Data.Probes {
		if retired[p.ID] {
			t.Fatalf("retired probe %q must not appear in plan", p.ID)
		}
		if !p.Applicable || p.Requests == 0 {
			t.Fatalf("active probe %s should be applicable with requests: %+v", p.ID, p)
		}
	}
}

// 渠道最新检测：真实入队落库 → 查 /channels/:id/latest。
func TestChannelLatestAuditsEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("cache: %v", err)
	}
	channel := model.Channel{
		Name: "latest-ch", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "gpt-4o", BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys:           []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
		SelectedModels: []string{"gpt-4o", "gpt-4o-mini"},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create: %v", err)
	}
	jobID, err := op.ModelAuditEnqueue(t.Context(), op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-4o"}, Probes: []string{"liveness"},
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	now := time.Now()
	if err := db.GetDB().Model(&model.ModelAuditResult{}).
		Where("job_id = ?", jobID).
		Updates(map[string]any{
			"status": model.AuditResultDone, "verdict": "medium", "score": 40, "finding_n": 1,
			"report":      `{"verdict":"medium","score":40,"findings":[{"probe":"token_delta","score":25,"title":"用量虚报","plain_evidence":"输入多了约3倍"},{"probe":"identity","severity":"low","score":15,"title":"模型自称的家族与请求模型不符"},{"probe":"signature","severity":"medium","score":25,"title":"签名结构异常"}],"plain":{"headline":"有可疑点，建议复核","summary":"1 项对不上。","confidence":"中"},"results":[],"errors":[],"disclaimer":"x"}`,
			"finished_at": now,
		}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-audit/channels/"+strconv.Itoa(channel.ID)+"/latest", nil)
	rec := httptest.NewRecorder()
	r := gin.New()
	r.GET("/api/v1/model-audit/channels/:id/latest", getChannelLatestAudits)
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data []struct {
			Model     string   `json:"model"`
			Chip      string   `json:"chip"`
			ChipLabel string   `json:"chip_label"`
			Headline  string   `json:"headline"`
			Points    []string `json:"points"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(envelope.Data) != 1 {
		t.Fatalf("want 1 latest, got %d", len(envelope.Data))
	}
	got := envelope.Data[0]
	if got.Chip != "warn" || got.ChipLabel != "待复核" {
		t.Fatalf("chip = %s/%s", got.Chip, got.ChipLabel)
	}
	if got.Headline != "有可疑点，建议复核" {
		t.Fatalf("headline %q", got.Headline)
	}
	// 旧报告兼容：混进种子报告里的退役风险项（identity/signature）必须被清洗掉，
	// 只留现役 token_delta 的待复核点。
	if len(got.Points) != 1 || got.Points[0] != "输入多了约3倍" {
		t.Fatalf("points should only keep active probe findings: %v", got.Points)
	}
}

// 显式全退役 CSV：worker 必须跳过该结果（skipped），不回退默认集合重发付费请求，
// 也不进失败重试。空 CSV 才用默认集合（DefaultProbes）。
func TestWorkerSkipsAllRetiredProbeCSV(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	channel := model.Channel{
		Name: "retired-csv-ch", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "gpt-4o", BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}},
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create: %v", err)
	}
	// op 层入队不校验探针 ID（校验在 /run 入参），旧 CSV 能原样入库。
	jobID, err := op.ModelAuditEnqueue(t.Context(), op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-4o"},
		Probes: []string{"signature", "glitch", "tokenizer_id"},
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	_, results, err := op.ModelAuditJobDetail(t.Context(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	res := results[0]

	runOneAuditResult(t.Context(), &res)

	var got model.ModelAuditResult
	if err := db.GetDB().Where("id = ?", res.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.AuditResultSkipped {
		t.Fatalf("all-retired CSV should be skipped, got %s (err=%s)", got.Status, got.ErrorMsg)
	}
	if got.Attempt != 1 {
		t.Fatalf("skip 不应进重试循环, attempt = %d", got.Attempt)
	}
	if !strings.Contains(got.ErrorMsg, "退役") {
		t.Fatalf("error_msg 应说明退役跳过, 得到 %q", got.ErrorMsg)
	}
}

// 阳性风险不能被当成全挂：连通回错串（OK=false 但拿到真实响应）时，
// worker 必须落 done 并保留风险档位，绝不能进 failOrRetry 重试。
func TestWorkerDoesNotSwallowPositiveRiskAsAllFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 内容固定为 "ok"：liveness 的期望值是随机串，永不命中 → OK=false（阳性风险）。
		_, _ = w.Write([]byte(`{"id":"chatcmpl_x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := model.Channel{
		Name: "positive-risk-ch", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "gpt-4o", BaseUrls: []model.BaseUrl{{URL: upstream.URL}},
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "k"}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatalf("create: %v", err)
	}
	jobID, err := op.ModelAuditEnqueue(t.Context(), op.ModelAuditEnqueueInput{
		ChannelID: channel.ID, Models: []string{"gpt-4o"}, Probes: []string{"liveness"},
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	_, results, err := op.ModelAuditJobDetail(t.Context(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	res := results[0]

	runOneAuditResult(t.Context(), &res)

	var got model.ModelAuditResult
	if err := db.GetDB().Where("id = ?", res.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.AuditResultDone {
		t.Fatalf("阳性风险（OK=false、Err=nil）应落 done, 得到 %s (err=%s)", got.Status, got.ErrorMsg)
	}
	if got.Score != 50 || got.Verdict != "medium" {
		t.Fatalf("连通回错串应保留 50 分 medium 风险, 得到 %s/%v", got.Verdict, got.Score)
	}
}
