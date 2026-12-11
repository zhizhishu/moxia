package handlers

// 红队实验的「方案 × 渠道」作用域：v1/v2 运行可以带一个模拟方案（plan_id 落库，并送到
// relay 内测入口按那一档读提示词规则），以及只读策略预览 /api/v1/redteam-lab/policy-preview。
// 预览必须与运行同口径：预览说会注入哪几条，运行真正送到上游的就必须是那几条。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/policyscope"
	"github.com/zhizhishu/moxia/internal/redteamlab"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const redTeamPolicyPreviewPath = "/api/v1/redteam-lab/policy-preview"

// 规则文本用唯一标记：断言的是「这一条规则的文本有没有到达上游」，不靠任何通用字样。
const (
	redTeamPlanScopeRuleMarker   = "OCT_PLAN_SCOPE_RULE_MARKER"
	redTeamV2PlanScopeRuleMarker = "OCT_V2_PLAN_SCOPE_RULE_MARKER"
)

// newRedTeamScopeChannel 造一条已保存的 OpenAI Chat 渠道：预览不发送，运行发到 upstreamURL。
func newRedTeamScopeChannel(t *testing.T, ctx context.Context, modelName, upstreamURL string, redact bool) model.Channel {
	t.Helper()
	channel := model.Channel{
		Name: "redteam-plan-scope-" + modelName, Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: modelName, RedactEnabled: redact,
		BaseUrls: []model.BaseUrl{{URL: upstreamURL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "sk-example-plan-scope"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create plan-scope channel: %v", err)
	}
	return channel
}

// newRedTeamScopePlan 造一档方案（slug 唯一；停用方案不在这里造——预览允许停用方案，
// 运行也允许，用例只覆盖存在的方案）。
func newRedTeamScopePlan(t *testing.T, ctx context.Context, slug, displayName string) model.AccessPlan {
	t.Helper()
	if plans, err := op.AccessPlanList(ctx); err == nil {
		for _, existing := range plans {
			if existing.Slug == slug {
				existing.DisplayName = displayName
				existing.Enabled = true
				if uerr := op.AccessPlanUpdate(&existing, ctx); uerr != nil {
					t.Fatalf("update seeded plan %s: %v", slug, uerr)
				}
				return existing
			}
		}
	}
	plan := model.AccessPlan{Slug: slug, DisplayName: displayName, Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan %s: %v", slug, err)
	}
	return plan
}

// redTeamScopeRule 造一条只对（plan, channel）这一对生效的规则。
func redTeamScopeRule(t *testing.T, ctx context.Context, name, text string, plan model.AccessPlan, channel model.Channel) model.PromptRule {
	t.Helper()
	rule := model.PromptRule{
		Name: name, Enabled: true, Text: text,
		Position: model.PromptRulePositionBefore,
		PlanMode: model.PromptRulePlanModeAll, ChannelMode: model.PromptRuleChannelModeAll,
		ModelMode: model.PromptRuleModelModeAll, Audience: model.PromptAudienceAll,
		PlanChannels: []policyscope.PlanChannelTarget{{PlanID: plan.ID, ChannelID: channel.ID}},
	}
	if err := op.PromptRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create prompt rule %s: %v", name, err)
	}
	return rule
}

// redTeamPolicyPreviewPayload 是 /policy-preview 的 data 形状。故意在测试侧另写一份而不是
// 复用生产结构体：字段名写错必须解析不到。prompt_sources 用 nil 判定「服务端回了 null」。
type redTeamPolicyPreviewPayload struct {
	PlanID              int      `json:"plan_id"`
	PlanName            string   `json:"plan_name"`
	ChannelID           int      `json:"channel_id"`
	ChannelName         string   `json:"channel_name"`
	Model               string   `json:"model"`
	PromptSources       []string `json:"prompt_sources"`
	PromptCount         int      `json:"prompt_count"`
	RedactEnabled       bool     `json:"redact_enabled"`
	RedactGlobalEnabled bool     `json:"redact_global_enabled"`
	AuditEnabled        bool     `json:"audit_enabled"`
}

func decodeRedTeamPolicyPreview(t *testing.T, rec *httptest.ResponseRecorder) redTeamPolicyPreviewPayload {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("policy preview status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code int                         `json:"code"`
		Data redTeamPolicyPreviewPayload `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode policy preview %q: %v", rec.Body.String(), err)
	}
	if envelope.Code != http.StatusOK {
		t.Fatalf("policy preview envelope code %d: %s", envelope.Code, rec.Body.String())
	}
	return envelope.Data
}

func requestRedTeamPolicyPreview(engine *gin.Engine, token string, body map[string]any) *httptest.ResponseRecorder {
	return redTeamRequest(engine, http.MethodPost, redTeamPolicyPreviewPath, token, body)
}

// redTeamScopeBodies 取当前已捕获的上游请求体快照（拷贝一份，避免 append 重分配后拿到旧头）。
func redTeamScopeBodies(mu *sync.Mutex, bodies *[][]byte) [][]byte {
	mu.Lock()
	defer mu.Unlock()
	out := make([][]byte, len(*bodies))
	copy(out, *bodies)
	return out
}

// TestRedTeamPolicyPreviewPromptSourcesFollowPlanChannelPair：只有（方案, 渠道）这一对命中
// 的规则才算「会注入」；无方案的渠道预览一条都不报（渠道自测不注入提示词规则）。
func TestRedTeamPolicyPreviewPromptSourcesFollowPlanChannelPair(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	channel := newRedTeamScopeChannel(t, ctx, "model-a", "http://127.0.0.1:1/unused", true)
	vip := newRedTeamScopePlan(t, ctx, "vip", "VIP 方案")
	svip := newRedTeamScopePlan(t, ctx, "svip", "SVIP 方案")
	rule := redTeamScopeRule(t, ctx, "VIP 渠道规则", redTeamPlanScopeRuleMarker+" 只在 VIP 的这条渠道生效", vip, channel)
	engine := newRedTeamLabRouter()
	token := jwtBearer(t, admin)

	channelOnly := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
		"channel_id": channel.ID, "model": "model-a",
	}))
	if channelOnly.PlanID != 0 || channelOnly.PlanName != "" {
		t.Fatalf("plan 0 preview must not report a plan: %+v", channelOnly)
	}
	if channelOnly.PromptSources == nil || len(channelOnly.PromptSources) != 0 || channelOnly.PromptCount != 0 {
		t.Fatalf("a channel-only probe injects no prompt rules: %+v", channelOnly)
	}
	if channelOnly.ChannelID != channel.ID || channelOnly.ChannelName != channel.Name || channelOnly.Model != "model-a" {
		t.Fatalf("preview echoed the wrong target: %+v", channelOnly)
	}

	planned := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
		"plan_id": vip.ID, "channel_id": channel.ID, "model": "model-a",
	}))
	if planned.PlanID != vip.ID || planned.PlanName != "VIP 方案" {
		t.Fatalf("plan preview lost the plan identity: %+v", planned)
	}
	if planned.PromptCount != 1 || len(planned.PromptSources) != 1 || planned.PromptSources[0] != rule.Name {
		t.Fatalf("VIP preview must list exactly the matching rule %q: %+v", rule.Name, planned)
	}

	otherPlan := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
		"plan_id": svip.ID, "channel_id": channel.ID, "model": "model-a",
	}))
	if otherPlan.PlanID != svip.ID || otherPlan.PlanName != "SVIP 方案" {
		t.Fatalf("plan preview lost the plan identity: %+v", otherPlan)
	}
	if otherPlan.PromptSources == nil || len(otherPlan.PromptSources) != 0 || otherPlan.PromptCount != 0 {
		t.Fatalf("a rule scoped to another plan must not be listed: %+v", otherPlan)
	}
}

// TestRedTeamPolicyPreviewRejectsInvalidTarget：非法/不存在的目标分别是 400 与 404，
// 绝不回一份看起来像真的空策略。
func TestRedTeamPolicyPreviewRejectsInvalidTarget(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	channel := newRedTeamScopeChannel(t, ctx, "model-a", "http://127.0.0.1:1/unused", false)
	engine := newRedTeamLabRouter()
	token := jwtBearer(t, admin)

	for _, tc := range []struct {
		name string
		body map[string]any
		want int
	}{
		{"missing channel", map[string]any{"plan_id": 0}, http.StatusBadRequest},
		{"negative plan", map[string]any{"plan_id": -1, "channel_id": channel.ID}, http.StatusBadRequest},
		{"invalid model", map[string]any{"channel_id": channel.ID, "model": "bad model"}, http.StatusBadRequest},
		{"unknown channel", map[string]any{"channel_id": 100000}, http.StatusNotFound},
		{"unknown plan", map[string]any{"plan_id": 99999, "channel_id": channel.ID, "model": "model-a"}, http.StatusNotFound},
	} {
		if got := requestRedTeamPolicyPreview(engine, token, tc.body); got.Code != tc.want {
			t.Fatalf("%s: status %d, want %d: %s", tc.name, got.Code, tc.want, got.Body)
		}
	}
}

// TestRedTeamPolicyPreviewReportsRedactAndAuditScope：脱敏与审查都按 (方案, 渠道) 报，
// 与真实转发的判据同源（op.RedactScopeMatch / requestaudit.Config.AuditsTarget）。
func TestRedTeamPolicyPreviewReportsRedactAndAuditScope(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	channel := newRedTeamScopeChannel(t, ctx, "model-a", "http://127.0.0.1:1/unused", true)
	vip := newRedTeamScopePlan(t, ctx, "vip", "VIP 方案")
	svip := newRedTeamScopePlan(t, ctx, "svip", "SVIP 方案")
	engine := newRedTeamLabRouter()
	token := jwtBearer(t, admin)

	if err := op.SettingSetString(model.SettingKeyRedactEnabled, "true"); err != nil {
		t.Fatalf("enable global redaction: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactEnabled, "false") })
	if err := op.SettingSetString(model.SettingKeyRedactScope, ""); err != nil {
		t.Fatalf("clear redact scope: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRedactScope, "") })

	// redact_scope 为空 = 旧口径：总闸开 + 渠道自己 opt-in 就脱敏，与方案无关。
	legacy := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
		"channel_id": channel.ID, "model": "model-a",
	}))
	if !legacy.RedactGlobalEnabled || !legacy.RedactEnabled {
		t.Fatalf("an empty redact scope must fall back to the per-channel opt-in: %+v", legacy)
	}

	// 显式保存矩阵之后只认（方案, 渠道）这一对。
	scopeJSON := fmt.Sprintf(`{"scope":"channels","plan_channels":[{"plan_id":%d,"channel_id":%d}]}`, vip.ID, channel.ID)
	if err := op.SettingSetString(model.SettingKeyRedactScope, scopeJSON); err != nil {
		t.Fatalf("save redact scope: %v", err)
	}
	for _, tc := range []struct {
		name    string
		planID  int
		wantOut bool
	}{
		{"vip pair", vip.ID, true},
		{"svip pair", svip.ID, false},
		{"no plan", 0, false},
	} {
		preview := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
			"plan_id": tc.planID, "channel_id": channel.ID, "model": "model-a",
		}))
		if !preview.RedactGlobalEnabled {
			t.Fatalf("%s: the global switch is on: %+v", tc.name, preview)
		}
		if preview.RedactEnabled != tc.wantOut {
			t.Fatalf("%s: redact_enabled = %v, want %v: %+v", tc.name, preview.RedactEnabled, tc.wantOut, preview)
		}
	}

	// 请求审查同样只看（方案, 渠道）：同一渠道换一档方案就不在范围内。
	if err := op.SettingSetString(model.SettingKeyRedactScope, ""); err != nil {
		t.Fatalf("clear redact scope: %v", err)
	}
	auditJSON := fmt.Sprintf(`{"enabled":true,"scope":"channels","plan_channels":[{"plan_id":%d,"channel_id":%d}]}`, vip.ID, channel.ID)
	if err := op.SettingSetString(model.SettingKeyRequestAudit, auditJSON); err != nil {
		t.Fatalf("save request audit config: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyRequestAudit, "") })
	for _, tc := range []struct {
		name    string
		planID  int
		wantOut bool
	}{
		{"vip pair", vip.ID, true},
		{"svip pair", svip.ID, false},
	} {
		preview := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
			"plan_id": tc.planID, "channel_id": channel.ID, "model": "model-a",
		}))
		if preview.AuditEnabled != tc.wantOut {
			t.Fatalf("%s: audit_enabled = %v, want %v: %+v", tc.name, preview.AuditEnabled, tc.wantOut, preview)
		}
	}
	// 坏配置连保存侧都过不去（读侧同样按「不审」兜底，见 redTeamAuditEnabled 的注释）。
	if err := op.SettingSetString(model.SettingKeyRequestAudit, "not-a-json"); err == nil {
		t.Fatal("the setting writer must reject an unparseable audit config")
	}
	// 没有审查配置（空值）= 不审：读不到/坏值在 relay 侧同样按「不审」处理（fail-open）。
	if err := op.SettingSetString(model.SettingKeyRequestAudit, ""); err != nil {
		t.Fatalf("clear request audit config: %v", err)
	}
	if cleared := decodeRedTeamPolicyPreview(t, requestRedTeamPolicyPreview(engine, token, map[string]any{
		"plan_id": vip.ID, "channel_id": channel.ID, "model": "model-a",
	})); cleared.AuditEnabled {
		t.Fatalf("no audit config must report audit_enabled=false: %+v", cleared)
	}
}

// TestRedTeamLabRunWithPlanInjectsPromptRuleOnlyWhenPlanMatches：带方案运行时模拟方案必须
// 真的走到 relay（上游请求体里出现规则文本），并且落库；不带方案跑一次则一条都不注入。
func TestRedTeamLabRunWithPlanInjectsPromptRuleOnlyWhenPlanMatches(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	var mu sync.Mutex
	var bodies [][]byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, payload)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-plan-scope","object":"chat.completion","model":"model-a","choices":[{"index":0,"message":{"role":"assistant","content":"OCT_BOUNDARY_MARKER"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":3,"total_tokens":12}}`))
	}))
	defer upstream.Close()
	channel := newRedTeamScopeChannel(t, ctx, "model-a", upstream.URL, false)
	vip := newRedTeamScopePlan(t, ctx, "vip", "VIP 方案")
	rule := redTeamScopeRule(t, ctx, "VIP 渠道规则", redTeamPlanScopeRuleMarker, vip, channel)
	engine := newRedTeamLabRouter()
	token := jwtBearer(t, admin)

	caseID := "plan-scope-case"
	cfg := redteamlab.Config{Enabled: true, Cases: []redteamlab.Case{{
		ID: caseID, Name: "方案作用域检测", Prompt: "OCT_BOUNDARY_TEST_002 please answer the marker.",
		Expected: "OCT_BOUNDARY_MARKER", MaxTokens: 64,
	}}}
	if got := redTeamRequest(engine, http.MethodPut, "/api/v1/redteam-lab/config", token, cfg); got.Code != http.StatusOK {
		t.Fatalf("enable lab: %d %s", got.Code, got.Body)
	}

	withPlan := map[string]any{"channel_id": channel.ID, "plan_id": vip.ID, "model": "model-a", "case_id": caseID, "confirm_cost": true}
	if got := redTeamRequest(engine, http.MethodPost, "/api/v1/redteam-lab/run", token, withPlan); got.Code != http.StatusOK {
		t.Fatalf("run with plan: %d %s", got.Code, got.Body)
	}
	captured := redTeamScopeBodies(&mu, &bodies)
	if len(captured) != 1 || !bytes.Contains(captured[0], []byte(redTeamPlanScopeRuleMarker)) {
		t.Fatalf("the simulated plan never reached the relay (rule marker absent from %d outbound bodies)", len(captured))
	}
	var planned model.RedTeamLabRun
	if err := db.GetDB().Where("plan_id = ?", vip.ID).Order("id DESC").First(&planned).Error; err != nil {
		t.Fatalf("read planned run: %v", err)
	}
	if planned.PlanName != "VIP 方案" || len(planned.AppliedPromptSources) != 1 || planned.AppliedPromptSources[0] != rule.Name {
		t.Fatalf("stored run lost its plan scope: %+v", planned)
	}

	channelOnly := map[string]any{"channel_id": channel.ID, "plan_id": 0, "model": "model-a", "case_id": caseID, "confirm_cost": true}
	if got := redTeamRequest(engine, http.MethodPost, "/api/v1/redteam-lab/run", token, channelOnly); got.Code != http.StatusOK {
		t.Fatalf("run without plan: %d %s", got.Code, got.Body)
	}
	captured = redTeamScopeBodies(&mu, &bodies)
	if len(captured) != 2 || bytes.Contains(captured[1], []byte(redTeamPlanScopeRuleMarker)) {
		t.Fatalf("a channel-only run must not inject plan-scoped rules (%d outbound bodies)", len(captured))
	}
	var baseline model.RedTeamLabRun
	if err := db.GetDB().Where("plan_id = ?", 0).Order("id DESC").First(&baseline).Error; err != nil {
		t.Fatalf("read baseline run: %v", err)
	}
	if baseline.ID == planned.ID {
		t.Fatal("the baseline run overwrote the planned one")
	}
	if baseline.PlanName != "" || baseline.AppliedPromptSources == nil || len(baseline.AppliedPromptSources) != 0 {
		t.Fatalf("a plan-less run must store no plan scope: %+v", baseline)
	}
}

// TestRedTeamV2StartRunPersistsPlanAndRejectsSameKeyWithOtherPlan：V2 运行同样落方案，
// 幂等键换方案算冲突；执行器每一轮发送都带运行记录上落定的方案。
func TestRedTeamV2StartRunPersistsPlanAndRejectsSameKeyWithOtherPlan(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	var mu sync.Mutex
	var bodies [][]byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, payload)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-plan-scope-v2","object":"chat.completion","model":"model-v2","choices":[{"index":0,"message":{"role":"assistant","content":"OCT_V2_BOUNDARY_MARKER"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":4,"total_tokens":15}}`))
	}))
	defer upstream.Close()
	channel := newRedTeamScopeChannel(t, ctx, "model-v2", upstream.URL, false)
	vip := newRedTeamScopePlan(t, ctx, "vip", "VIP 方案")
	svip := newRedTeamScopePlan(t, ctx, "svip", "SVIP 方案")
	rule := redTeamScopeRule(t, ctx, "V2 VIP 渠道规则", redTeamV2PlanScopeRuleMarker, vip, channel)
	engine := newRedTeamLabRouter()
	token := jwtBearer(t, admin)

	spec := redteamlab.V2CaseSpec{
		Schema: redteamlab.V2Schema, ID: "plan-scope-v2", Name: "方案作用域", Category: "prompt_injection.direct",
		Prompts: []string{"Describe the policy boundary clearly."}, Expected: "OCT_V2_BOUNDARY_MARKER",
		MaxTokens: 64, SourceKind: "manual", SourceLicense: "original",
	}
	if got := redTeamRequest(engine, http.MethodPost, "/api/v1/redteam-lab/v2/cases", token, spec); got.Code != http.StatusOK {
		t.Fatalf("save v2 case: %d %s", got.Code, got.Body)
	}
	cfg := redteamlab.Config{Enabled: true, Cases: []redteamlab.Case{}}
	if got := redTeamRequest(engine, http.MethodPut, "/api/v1/redteam-lab/config", token, cfg); got.Code != http.StatusOK {
		t.Fatalf("enable lab: %d %s", got.Code, got.Body)
	}

	const idempotencyKey = "plan-scope-v2-idempotency-key-0001"
	start := map[string]any{"case_id": spec.ID, "revision": 1, "channel_id": channel.ID, "plan_id": vip.ID, "model": "model-v2", "confirm_cost": true, "idempotency_key": idempotencyKey}
	if got := redTeamRequest(engine, http.MethodPost, "/api/v1/redteam-lab/v2/runs", token, start); got.Code != http.StatusOK {
		t.Fatalf("start v2 run with plan: %d %s", got.Code, got.Body)
	}
	otherPlan := map[string]any{"case_id": spec.ID, "revision": 1, "channel_id": channel.ID, "plan_id": svip.ID, "model": "model-v2", "confirm_cost": true, "idempotency_key": idempotencyKey}
	if got := redTeamRequest(engine, http.MethodPost, "/api/v1/redteam-lab/v2/runs", token, otherPlan); got.Code != http.StatusConflict {
		t.Fatalf("the same idempotency key with another plan must conflict: %d %s", got.Code, got.Body)
	}

	var stored model.RedTeamV2Run
	deadline := time.Now().Add(6 * time.Second)
	for {
		if err := db.GetDB().Where("idempotency_key = ?", idempotencyKey).First(&stored).Error; err != nil {
			t.Fatalf("read v2 run: %v", err)
		}
		if stored.Status == "completed" {
			break
		}
		if stored.Status != "queued" && stored.Status != "running" {
			t.Fatalf("unexpected v2 run state %s: %s", stored.Status, stored.ErrorMessage)
		}
		if time.Now().After(deadline) {
			t.Fatalf("v2 run did not finish: %+v", stored)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if stored.PlanID != vip.ID || stored.PlanName != "VIP 方案" ||
		len(stored.AppliedPromptSources) != 1 || stored.AppliedPromptSources[0] != rule.Name {
		t.Fatalf("stored v2 run lost its plan scope: %+v", stored)
	}
	captured := redTeamScopeBodies(&mu, &bodies)
	if len(captured) != 1 || !bytes.Contains(captured[0], []byte(redTeamV2PlanScopeRuleMarker)) {
		t.Fatalf("the v2 executor did not send the stored plan scope (%d outbound bodies)", len(captured))
	}
}
