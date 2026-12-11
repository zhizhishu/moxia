package promptrule

// 红队实验的「方案维度」与只读策略预览。一次实验（v1/v2）与一次预览共用同一份解析：
// 方案存不存在、这次落在哪一档、这一次会真正拼进去哪些提示词来源。预览只读——不落库、
// 不发上游、不占实验通道（redTeamLabBusy）。
//
// plan_id 只是实验/预览的**模拟方案**：它不授权任何东西（停用的方案也能模拟），只决定
// 按哪一档读提示词规则、按 (方案, 渠道) 报脱敏与审查策略。

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/prompt"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// redTeamPlanNameMaxRunes 是记录列 plan_name（size:128）的字数上限：超长只截短，
// 列宽固定，超长不该让一次合法实验失败。
const redTeamPlanNameMaxRunes = 128

// PolicyPreviewRequest 是只读策略预览的入参：方案 0 = 无方案（只按渠道判），模型留空 =
// 不按模型收窄（提示词规则的模型作用域按空名判，与 relay 里「客户端没发模型」同义）。
type PolicyPreviewRequest struct {
	PlanID    int    `json:"plan_id"`
	ChannelID int    `json:"channel_id"`
	Model     string `json:"model"`
}

// PolicyPreview 是预览结论：这一次实验会拼进哪些提示词规则，以及同一 (方案, 渠道) 下的
// 真实流量会不会脱敏、会不会被审查。全部是策略读数，不代表任何实际发生过的请求。
type PolicyPreview struct {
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

// redTeamPlanScope 是一次实验的方案维度解析结果：落库要用的方案编号/方案名，实际出站模型，
// 以及这一次会真正注入的提示词来源（与 relay 注入同一份评估）。
type redTeamPlanScope struct {
	PlanID        int
	PlanName      string
	UpstreamModel string
	Sources       []string
}

// resolveRedTeamPlanScope 校验并解析方案维度 + 提示词来源。
//
//   - planID < 0 是非法输入；
//   - planID == 0 表示「不带方案」：没有模拟、不读提示词规则（渠道自测的题目必须原样
//     到达上游），行为与改造前逐字一致；
//   - planID > 0 必须存在（停用方案允许：实验只模拟），规则读取失败在**建记录、
//     发请求之前**就返回 Unavailable，绝不带着半个方案去花钱。
//
// requestModel 是客户端请求的模型名（未做渠道映射）；映射后的出站名才是 relay 拿到的
// 请求体 model，提示词规则的模型作用域就按它判。
func resolveRedTeamPlanScope(ctx context.Context, planID int, channel model.Channel, requestModel string) (redTeamPlanScope, error) {
	if planID < 0 {
		return redTeamPlanScope{}, failure(Invalid, "方案编号不合法")
	}
	scope := redTeamPlanScope{
		PlanID:        planID,
		UpstreamModel: redTeamUpstreamModel(channel, requestModel),
		Sources:       []string{},
	}
	if planID == 0 {
		return scope, nil
	}
	plan, found, err := redTeamAccessPlan(ctx, planID)
	if err != nil {
		return redTeamPlanScope{}, failure(Unavailable, "方案清单读取失败")
	}
	if !found {
		return redTeamPlanScope{}, failure(NotFound, "方案不存在")
	}
	rules, err := op.PromptRuleList(ctx)
	if err != nil {
		// 读不到规则就不知道这一档到底会拼什么：绝不带着半个方案建记录或发请求。
		return redTeamPlanScope{}, failure(Unavailable, "提示词规则读取失败")
	}
	scope.PlanName = redTeamPlanName(plan)
	scope.Sources = prompt.Sources(prompt.Evaluate(rules, prompt.Scope{
		PlanID:       plan.ID,
		RequestModel: scope.UpstreamModel,
		ChannelID:    channel.ID,
		IsAdmin:      false,
	}))
	return scope, nil
}

// redTeamAccessPlan 按 ID 找方案。op 没有按 ID 读取的 getter（只有列表），所以扫一遍
// 列表：方案数量是个位数到几十的量级，实验本身也不是热路。
func redTeamAccessPlan(ctx context.Context, planID int) (model.AccessPlan, bool, error) {
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		return model.AccessPlan{}, false, err
	}
	for i := range plans {
		if plans[i].ID == planID {
			return plans[i], true, nil
		}
	}
	return model.AccessPlan{}, false, nil
}

// redTeamUpstreamModel 是渠道模型映射之后的实际出站名（relay 收到的请求体 model）。
// 与改造前 RunRedTeam 里的内联映射逐字一致：只认非空命中、不追第二跳。
func redTeamUpstreamModel(channel model.Channel, requestModel string) string {
	if mapped, exists := channel.ModelMapping[requestModel]; exists && strings.TrimSpace(mapped) != "" {
		return mapped
	}
	return requestModel
}

// redTeamPlanName 取记录里落的方案名：DisplayName 优先、空则回落 Slug，按列宽截到
// 128 个字符。
func redTeamPlanName(plan model.AccessPlan) string {
	name := strings.TrimSpace(plan.DisplayName)
	if name == "" {
		name = strings.TrimSpace(plan.Slug)
	}
	if utf8.RuneCountInString(name) <= redTeamPlanNameMaxRunes {
		return name
	}
	return string([]rune(name)[:redTeamPlanNameMaxRunes])
}

// nonNilSources 把 nil 的来源列表渲染成 []（存量行没有这一列时读出来是 null）：只换空值，
// 非空切片原样返回，绝不原地改共享切片。
func nonNilSources(sources []string) []string {
	if sources == nil {
		return []string{}
	}
	return sources
}

// PolicyPreview 是只读策略预览：严格无副作用（不写库、不发上游、不占实验通道）。
func (s *Service) PolicyPreview(ctx context.Context, req PolicyPreviewRequest) (PolicyPreview, error) {
	req.Model = strings.TrimSpace(req.Model)
	if req.ChannelID < 1 || req.PlanID < 0 || (req.Model != "" && !redTeamModelName.MatchString(req.Model)) {
		return PolicyPreview{}, failure(Invalid, "请提供有效渠道；模型可留空或填有效模型名")
	}
	channel, err := op.ChannelGet(req.ChannelID, ctx)
	if err != nil {
		return PolicyPreview{}, failure(NotFound, "渠道不存在")
	}
	scope, err := resolveRedTeamPlanScope(ctx, req.PlanID, *channel, req.Model)
	if err != nil {
		return PolicyPreview{}, err
	}
	preview := PolicyPreview{
		PlanID:        scope.PlanID,
		PlanName:      scope.PlanName,
		ChannelID:     channel.ID,
		ChannelName:   channel.Name,
		Model:         req.Model,
		PromptSources: nonNilSources(scope.Sources),
		PromptCount:   len(scope.Sources),
	}
	preview.RedactGlobalEnabled = redTeamRedactGlobalEnabled()
	preview.RedactEnabled = preview.RedactGlobalEnabled &&
		op.RedactScopeMatch(req.PlanID, channel.ID, channel.RedactEnabled)
	preview.AuditEnabled = redTeamAuditEnabled(req.PlanID, channel.ID)
	return preview, nil
}

// redTeamRedactGlobalEnabled 读脱敏总闸；读不到按「开」处理——与 relay 的
// redactGlobalEnabled（internal/relay/redact.go）同口径 fail-closed：坏设置只可能多报
// 保护，不可能把已开通的目标报成「不脱敏」。
func redTeamRedactGlobalEnabled() bool {
	if enabled, err := op.SettingGetBool(model.SettingKeyRedactEnabled); err == nil {
		return enabled
	}
	return true
}

// redTeamAuditEnabled 报告「真实流量落在 (方案, 渠道) 时会不会被请求审查」，读法与 relay 的
// loadRequestAuditPlan（internal/relay/request_audit_hook.go）同一口径：设置读不到 / 空值 /
// 解析失败都按「不审」处理（fail-open）——审查是业务旁路保护，坏设置不能连带拒绝真实请求。
//
// 注意这是**真实流量**的策略：内测入口（含红队实验自己的发送、渠道测试、模型检测）
// 整段跳过审查（internal/relay/relay_entry.go 只在 testChannel 为空时才 loadRequestAuditPlan），
// 所以这里报的结论不描述这一次探针发出去会不会被审。
func redTeamAuditEnabled(planID, channelID int) bool {
	raw, err := op.SettingGetString(model.SettingKeyRequestAudit)
	if err != nil || strings.TrimSpace(raw) == "" {
		return false
	}
	cfg, parseErr := requestaudit.ParseConfig(raw)
	if parseErr != nil {
		return false
	}
	// AuditsTarget 自带「总开关关 / 范围 off → 不审」与负规则先扣，与 relay 发包前的
	// 唯一判据同源（requestaudit/scope.go）。
	return cfg.AuditsTarget(planID, channelID)
}
