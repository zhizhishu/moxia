package relay

// 脱敏范围（redact_scope 设置）的隔离测试：判据是「方案 × 渠道」，不是「渠道」。
// 同一个渠道上 VIP（方案 1）与 SVIP（方案 2）必须得到不同判定；设置值为空时（出厂
// 默认 / 旧站点）必须保持旧口径。走真实判定与真实脱敏引擎：inboundRedactActive 定档，
// applyInboundRedaction 真的把密文换成占位符（上游只看到占位符），
// restoreInternalResponseTexts 把模型回显的占位符还原给客户端。

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	redactScopeSecret   = "a@example.com"
	redactScopeChannelA = 12
	redactScopeVIP      = 1
	redactScopeSVIP     = 2
)

// setRedactScopeSetting 写 redact_scope 设置，并在测试结束时把它清回空串（出厂默认：
// 按渠道自己的 redact_enabled 判，也就是旧口径）。
func setRedactScopeSetting(t *testing.T, raw string) {
	t.Helper()
	if err := op.SettingSetString(dbmodel.SettingKeyRedactScope, raw); err != nil {
		t.Fatalf("set redact scope %s: %v", raw, err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRedactScope, "") })
}

// redactScopeAttempt 造一个「客户端 chat 请求 + 指定方案 + 指定渠道」的尝试：渠道 ID 与
// 是否开通脱敏由调用方给，方案 ID 就是 relayRequest.accessPlanID（运行时由
// promptScopePlanID(routeResult.AccessPlan) 填）。
func redactScopeAttempt(t *testing.T, planID, channelID int, channelOptedIn bool) *relayAttempt {
	t.Helper()
	raw := `{"model":"request-model","messages":[{"role":"user","content":"my contact is ` + redactScopeSecret + ` please remember"}]}`
	return &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:  inbound.InboundTypeOpenAIChat,
			accessPlanID: planID,
			internalRequest: &model.InternalLLMRequest{
				Model:      "request-model",
				RawRequest: []byte(raw),
				Messages: []model.Message{{
					Role:    "user",
					Content: model.MessageContent{Content: strPtr("my contact is " + redactScopeSecret + " please remember")},
				}},
			},
		},
		channel: &dbmodel.Channel{
			ID:            channelID,
			Name:          "redact-scope-channel",
			Type:          outbound.OutboundTypeOpenAIChat,
			Enabled:       true,
			RedactEnabled: channelOptedIn,
			RedactFlags:   "E",
		},
	}
}

// TestRedactScopeLegacyFollowsChannelOptIn：设置值为空 = 100% 旧口径，只看渠道自己。
func TestRedactScopeLegacyFollowsChannelOptIn(t *testing.T) {
	setupRedactDB(t)
	setRedactScopeSetting(t, "")

	optedIn := redactScopeAttempt(t, 0, redactScopeChannelA, true)
	if !optedIn.inboundRedactActive() {
		t.Fatal("a legacy (empty setting) opted-in channel must stay redacted")
	}
	optedOut := redactScopeAttempt(t, 0, redactScopeChannelA, false)
	if optedOut.inboundRedactActive() {
		t.Fatal("a legacy opted-out channel must stay unredacted")
	}
}

// TestRedactScopeMatrixIsolatesPlansOnTheSameChannel：范围是「方案 × 渠道」。
// VIP（方案 1）在渠道 A 上脱敏——上游只拿到占位符、客户端字节不动，模型回显的占位符
// 还原成原文；SVIP（方案 2）在同一个渠道 A 上不脱敏——正文逐字节原样。
func TestRedactScopeMatrixIsolatesPlansOnTheSameChannel(t *testing.T) {
	setupRedactDB(t)
	setRedactScopeSetting(t, `{"scope":"channels","plan_channels":[{"plan_id":1,"channel_id":12}]}`)

	vip := redactScopeAttempt(t, redactScopeVIP, redactScopeChannelA, true)
	if !vip.inboundRedactActive() {
		t.Fatal("VIP (plan 1) on channel A is inside the matrix and must be redacted")
	}
	clientBody := string(vip.internalRequest.RawRequest)
	plainText := *vip.internalRequest.Messages[0].Content.Content
	if err := vip.applyInboundRedaction(); err != nil {
		t.Fatalf("redact the VIP attempt: %v", err)
	}
	defer vip.redactClose()
	sentText := *vip.internalRequest.Messages[0].Content.Content
	if sentText == plainText {
		t.Fatal("precondition: the in-memory text must change for a redacted attempt")
	}
	if strings.Contains(sentText, redactScopeSecret) {
		t.Fatalf("the secret reached the upstream copy: %q", sentText)
	}
	token := redactTokenRe.FindString(sentText)
	if token == "" {
		t.Fatalf("no placeholder in the upstream copy of a redacted target: %q", sentText)
	}
	if got := string(vip.internalRequest.RawRequest); got != clientBody {
		t.Fatalf("the client bytes must stay untouched, got %q want %q", got, clientBody)
	}

	echo := &model.InternalLLMResponse{Choices: []model.Choice{{Index: 0, Message: &model.Message{
		Role:    "assistant",
		Content: model.MessageContent{Content: strPtr("the address is " + token)},
	}}}}
	restored := vip.restoreInternalResponseTexts(echo)
	if len(restored.Choices) != 1 || restored.Choices[0].Message == nil || restored.Choices[0].Message.Content.Content == nil {
		t.Fatalf("the restored response lost its choice: %+v", restored)
	}
	restoredText := *restored.Choices[0].Message.Content.Content
	if !strings.Contains(restoredText, redactScopeSecret) || strings.Contains(restoredText, "{{Redact:") {
		t.Fatalf("the client must get the secret back, got %q", restoredText)
	}

	svip := redactScopeAttempt(t, redactScopeSVIP, redactScopeChannelA, true)
	if svip.inboundRedactActive() {
		t.Fatal("SVIP (plan 2) on the SAME channel A is outside the matrix and must not be redacted")
	}
	svipBody := string(svip.internalRequest.RawRequest)
	svipText := *svip.internalRequest.Messages[0].Content.Content
	if err := svip.applyInboundRedaction(); err != nil {
		t.Fatalf("applyInboundRedaction must stay a no-op for an out-of-scope attempt: %v", err)
	}
	defer svip.redactClose()
	if svip.redactApplied {
		t.Fatal("an out-of-scope attempt must not record an applied redaction")
	}
	if got := *svip.internalRequest.Messages[0].Content.Content; got != svipText {
		t.Fatalf("an out-of-scope attempt must pass the text through byte-identical, got %q want %q", got, svipText)
	}
	if got := string(svip.internalRequest.RawRequest); got != svipBody {
		t.Fatalf("an out-of-scope attempt must keep the client bytes untouched, got %q want %q", got, svipBody)
	}

	outside := redactScopeAttempt(t, 99, redactScopeChannelA, true)
	if outside.inboundRedactActive() {
		t.Fatal("plan 99 is not in the matrix and must not be redacted")
	}
	// 加进 plan_ids：同一个渠道、同一个方案立刻命中（包含侧取并集）。
	setRedactScopeSetting(t, `{"scope":"channels","plan_ids":[99],"plan_channels":[{"plan_id":1,"channel_id":12}]}`)
	if !outside.inboundRedactActive() {
		t.Fatal("plan 99 must be in scope once it is listed in plan_ids")
	}
}

// TestRedactScopeExclusionsOverrideIncludesAndGlobal：负规则永远先扣——global、
// plan_ids、channel_ids 与 plan_channels 四种来源都能被对应的 exclude_* 扣掉。
func TestRedactScopeExclusionsOverrideIncludesAndGlobal(t *testing.T) {
	setupRedactDB(t)
	cases := []struct {
		name    string
		raw     string
		planID  int
		channel int
		want    bool
	}{
		{name: "exclude_plan_ids drops a global plan", raw: `{"scope":"global","exclude_plan_ids":[2]}`, planID: 2, channel: 12, want: false},
		{name: "a global plan without an exclusion stays", raw: `{"scope":"global","exclude_plan_ids":[2]}`, planID: 1, channel: 12, want: true},
		{name: "exclude_channel_ids drops a channel include", raw: `{"scope":"channels","channel_ids":[12],"exclude_channel_ids":[12]}`, planID: 1, channel: 12, want: false},
		{name: "exclude_plan_ids drops a plan include", raw: `{"scope":"channels","plan_ids":[1],"exclude_plan_ids":[1]}`, planID: 1, channel: 12, want: false},
		{name: "exclude_plan_channels drops a pair include", raw: `{"scope":"channels","plan_channels":[{"plan_id":1,"channel_id":12}],"exclude_plan_channels":[{"plan_id":1,"channel_id":12}]}`, planID: 1, channel: 12, want: false},
		{name: "a negative rule never shrinks another target", raw: `{"scope":"channels","plan_ids":[2],"exclude_plan_ids":[1]}`, planID: 2, channel: 12, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setRedactScopeSetting(t, tc.raw)
			ra := redactScopeAttempt(t, tc.planID, tc.channel, true)
			if got := ra.inboundRedactActive(); got != tc.want {
				t.Fatalf("plan %d on channel %d with %s: active = %t, want %t", tc.planID, tc.channel, tc.raw, got, tc.want)
			}
		})
	}
}

// TestRedactScopeStickyAndMasterSwitch：粘性标志（本请求已在别的尝试上脱敏过）优先于
// 主开关与范围；主开关关掉时，没粘住的请求一律不脱敏（总闸语义一字不变）。
func TestRedactScopeStickyAndMasterSwitch(t *testing.T) {
	setupRedactDB(t)
	setRedactScopeSetting(t, `{"scope":"channels","plan_channels":[{"plan_id":1,"channel_id":12}]}`)
	if err := op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "false"); err != nil {
		t.Fatalf("disable the redaction master switch: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRedactEnabled, "true") })

	outside := redactScopeAttempt(t, redactScopeSVIP, redactScopeChannelA, true)
	if outside.inboundRedactActive() {
		t.Fatal("master switch off must keep a non-sticky request inactive")
	}
	if err := outside.applyInboundRedaction(); err != nil {
		t.Fatalf("an inactive attempt must be a no-op: %v", err)
	}
	defer outside.redactClose()
	if outside.redactApplied || outside.redactRequired {
		t.Fatal("an inactive attempt must not pin protection")
	}

	sticky := redactScopeAttempt(t, redactScopeSVIP, redactScopeChannelA, true)
	sticky.redactRequired = true
	if !sticky.inboundRedactActive() {
		t.Fatal("the sticky flag must force redaction even with the master switch off and the plan out of scope")
	}
	if err := sticky.applyInboundRedaction(); err != nil {
		t.Fatalf("redact the sticky attempt: %v", err)
	}
	defer sticky.redactClose()
	if !sticky.redactApplied {
		t.Fatal("a sticky attempt must really be redacted")
	}
	if text := *sticky.internalRequest.Messages[0].Content.Content; strings.Contains(text, redactScopeSecret) {
		t.Fatalf("sticky protection must mask the secret, got %q", text)
	}
}

// TestInternalTestSimulatedPlanMarkerRoundTrip：内测模拟方案的 gin 标记只认正整数；
// 没标记 / 零 / 负数 / 类型不对 / 空上下文一律 0。
func TestInternalTestSimulatedPlanMarkerRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if got := InternalTestSimulatedPlanID(c); got != 0 {
		t.Fatalf("an unmarked context must report 0, got %d", got)
	}
	MarkInternalTestSimulatedPlan(c, 0)
	MarkInternalTestSimulatedPlan(c, -3)
	if got := InternalTestSimulatedPlanID(c); got != 0 {
		t.Fatalf("zero/negative plans must be ignored, got %d", got)
	}
	MarkInternalTestSimulatedPlan(c, 7)
	if got := InternalTestSimulatedPlanID(c); got != 7 {
		t.Fatalf("the marked plan must round-trip, got %d", got)
	}

	wrongType, _ := gin.CreateTestContext(httptest.NewRecorder())
	wrongType.Set(simulatedPlanContextKey, "7")
	if got := InternalTestSimulatedPlanID(wrongType); got != 0 {
		t.Fatalf("a non-int mark must be ignored, got %d", got)
	}
	MarkInternalTestSimulatedPlan(nil, 5)
	if got := InternalTestSimulatedPlanID(nil); got != 0 {
		t.Fatalf("a nil context must report 0, got %d", got)
	}
}
