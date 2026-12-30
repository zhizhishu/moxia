package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
	"gorm.io/gorm"
)

// Allow ordinary URLs in general conversation, but not credentials embedded
// in messages. Tool arguments and earlier text use the stricter SafeAgentText.
func SafeConversationText(s string) bool {
	return !privatePattern.MatchString(s) && !hasCredentialValue(s) && !evidenceSampleAuthField.MatchString(s) && !evidenceSampleSecretField.MatchString(s) && !strings.Contains(s, "-----BEGIN") && xredact.Secrets(s) == s
}

// SafeAgentText rejects suspicious field values instead of silently changing the
// proposed target. This is not used to filter the administrator's original logs.
func SafeAgentText(s string, max int) bool {
	if strings.TrimSpace(s) == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max || strings.ContainsRune(s, 0) {
		return false
	}
	return SafeConversationText(s) && !evidenceSamplePrivateKey.MatchString(s) && !evidenceSampleURL.MatchString(s) && !evidenceSampleGitHubToken.MatchString(s) && !evidenceSampleSlackToken.MatchString(s)
}

// Short reason codes are categorized locally. Never forward upstream errors,
// user agent strings, provider identifiers, arbitrary error codes or bodies.
func failureKind(code string) string {
	switch code {
	case "moxia_request_canceled":
		return "管理员终止"
	case "moxia_client_canceled", "octopus_client_canceled":
		return "客户端取消"
	case "moxia_upstream_stream_error":
		return "上游响应流异常，具体断点未知"
	case "moxia_route_unresolved", "octopus_route_unresolved":
		return "未选中可用路由"
	case "":
		return "没有错误码"
	default:
		return "其他错误，不能仅凭状态推断原因"
	}
}

func stageSummary(row model.RequestAuditRecord) string {
	if row.PolicyEvent != "" {
		return evidenceAuditPolicyEventLabel(row.PolicyEvent, row.PolicyCategory)
	}
	method := "未记录阶段"
	if row.Method != "" {
		method = evidenceAuditMethodLabel(row.Method)
	}
	return method + "：" + evidenceAuditVerdictLabel(row.Verdict)
}

// Read only this request's persisted metadata. Do not hydrate attachments or
// infer success from absence (including rows not yet flushed or already purged).
func InspectRequest(ctx context.Context, id int64) (Evidence, error) {
	if id <= 0 {
		return Evidence{}, ErrInvalidScope
	}
	if err := evidenceCheckStore("日志"); err != nil {
		return Evidence{}, err
	}
	conn := db.GetReadDB().WithContext(ctx)
	var row struct {
		UseTime, TotalAttempts, ErrorStatus int
		IsStream                            bool
		ErrorCode                           string
		Attempts                            []byte
	}
	err := conn.Model(&model.RelayLog{}).Select("use_time", "total_attempts", "is_stream", "error_status", "error_code", "attempts").Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Evidence{}, ErrRecordNotFound
	}
	if err != nil {
		return Evidence{}, evidenceWrapReadError("请求", err)
	}
	lines := []string{fmt.Sprintf("耗时 %d ms，业务尝试 %d 次，流式 %t", row.UseTime, row.TotalAttempts, row.IsStream), fmt.Sprintf("错误状态 %d（0 表示未记录）：%s", row.ErrorStatus, failureKind(row.ErrorCode))}
	lines = append(lines, requestAttemptFacts(row.Attempts)...)
	var stages []model.RequestAuditRecord
	const capRows = 10
	err = conn.Select("id", "method", "verdict", "policy_event", "policy_category").Where("relay_log_id = ?", id).Order("created_at ASC, id ASC").Limit(capRows + 1).Find(&stages).Error
	if err != nil {
		return Evidence{}, evidenceWrapReadError("审查", err)
	}
	if len(stages) == 0 {
		lines = append(lines, "未找到关联审查记录，不能据此推断是否送审。")
	}
	for i, v := range stages {
		if i == capRows {
			lines = append(lines, "仅列前 10 个阶段")
			break
		}
		lines = append(lines, fmt.Sprintf("审查记录 #%d，%s", v.ID, stageSummary(v)))
	}
	return Evidence{Title: "请求 #" + strconv.FormatInt(id, 10), Lines: lines}, nil
}

// Only stable site-local IDs, enums and measured values are needed for a
// follow-up. Never forward channel names, bodies, messages, paths or key IDs.
func requestAttemptFacts(raw []byte) []string {
	var attempts []model.ChannelAttempt
	if len(raw) == 0 || json.Unmarshal(raw, &attempts) != nil || len(attempts) == 0 {
		return nil
	}
	var facts []string
	const limit = 8
	for i, a := range attempts {
		if i == limit {
			facts = append(facts, "仅列前 8 条调度记录，不推断后续结果")
			break
		}
		kind := "未计为有效尝试"
		switch {
		case a.Msg == model.AttemptMsgRacedOut && a.Status == model.AttemptFailed:
			kind = "竞速取消，不计失败"
		case a.Status == model.AttemptSuccess:
			kind = "成功"
		case a.Status == model.AttemptFailed:
			kind = "失败"
		}
		if a.DispatchMode == "race" {
			kind = "并发 · " + kind
		} else if a.DispatchMode == "serial" {
			kind = "顺序 · " + kind
		}
		if a.ChannelID > 0 {
			kind = fmt.Sprintf("渠道 #%d · %s", a.ChannelID, kind)
		}
		if a.HTTPStatus >= 100 && a.HTTPStatus < 600 {
			kind += fmt.Sprintf(" · HTTP %d", a.HTTPStatus)
		}
		if a.Duration >= 0 {
			kind += fmt.Sprintf(" · %d ms", a.Duration)
		}
		facts = append(facts, kind)
	}
	return facts
}

// No automatic migration from local term hits, policy events, ambiguous hits
// or a missing historical stage to a suggested edit of a decision prompt.
func DecisionTarget(ctx context.Context, id uint) (string, error) {
	if id == 0 {
		return "", ErrInvalidScope
	}
	if err := evidenceCheckStore("审查"); err != nil {
		return "", err
	}
	var row model.RequestAuditRecord
	err := db.GetReadDB().WithContext(ctx).Select("id", "method", "rules_hit", "policy_event").Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", ErrRecordNotFound
	}
	if err != nil {
		return "", evidenceWrapReadError("审查", err)
	}
	key := strings.TrimSpace(row.RulesHit)
	if row.Method != "decisions" || row.PolicyEvent != "" || strings.Contains(key, ",") || !SafeAgentText(key, 128) {
		return "", nil
	}
	return key, nil
}

func InspectPromptScope(ctx context.Context, id int) (Evidence, error) {
	if id <= 0 {
		return Evidence{}, ErrInvalidScope
	}
	if err := evidenceCheckStore("提示词"); err != nil {
		return Evidence{}, err
	}
	var row model.PromptRule
	err := db.GetReadDB().WithContext(ctx).Select("id", "enabled", "sort", "position", "audience", "plan_mode", "channel_mode", "model_mode", "plan_ids", "channel_ids", "models", "plan_channels", "exclude_plan_ids", "exclude_channel_ids", "exclude_plan_channels").Where("id = ?", id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Evidence{}, ErrRecordNotFound
	}
	if err != nil {
		return Evidence{}, evidenceWrapReadError("提示词", err)
	}
	return Evidence{Title: fmt.Sprintf("提示词规则 #%d（不含正文）", id), Lines: []string{
		fmt.Sprintf("启用 %t，顺序 %d", row.Enabled, row.Sort), evidencePromptPositionLabel(row.Position),
		"受众：" + evidencePromptAudienceLabel(row.Audience), "范围：" + evidencePromptScopeLabel(row),
		fmt.Sprintf("方案 %d 个，渠道 %d 个，模型 %d 个，组合 %d 个；排除方案 %d 个，排除渠道 %d 个，排除组合 %d 个", len(row.PlanIDs), len(row.ChannelIDs), len(row.Models), len(row.PlanChannels), len(row.ExcludePlanIDs), len(row.ExcludeChannelIDs), len(row.ExcludePlanChannels)),
		"这是当前设置，不是请求命中证明。",
	}}, nil
}
