package op

import (
	"context"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func RelayLogRedact(relayLog model.RelayLog) model.RelayLog {
	relayLog.RequestContent = ""
	relayLog.ResponseContent = ""
	// UpstreamRequestBody 是完整出站请求体（含 system/messages/tools），
	// 与 RequestContent 同一敏感级别——受限 key / 非管理员读取时必须一起清掉。
	relayLog.UpstreamRequestBody = ""
	// 调试详情含请求头、上游地址、错误原文：同样只给管理员。
	relayLog.DebugInfo = nil
	relayLog.Attachments = nil
	relayLog.PendingAttachments = nil
	relayLog.RequestIP = ""
	// 先算再清: Attempts 一旦置空就再也算不出输出完整性, 而非管理员只看得到摘要。
	relayLog.OutputIncomplete = relayLog.OutputIncomplete || model.RelayLogOutputIncomplete(relayLog.Attempts)
	// 尝试链整份下发给非管理员的路径就到这里断了: 挂在 ChannelAttempt 上的
	// CacheSummary（出站断点位置）因此一并不可见，普通用户零泄漏。
	relayLog.Attempts = nil
	if relayLog.Error != "" {
		relayLog.Error = "[redacted]"
	}
	// 错误码/状态也必须降级成统一公开值：受限 key 与普通用户拿不到原始上游状态
	// （例如 429）——否则把 attempts 藏了等于白藏，一个 error_status 就把真相漏完。
	relayLog.RequestModelName = userRequestModel(&relayLog)
	status, code := relayLogPublicFailure(relayLog)
	relayLog.ErrorStatus, relayLog.ErrorCode = status, code
	// 轮次/等待属于调度诊断，与非管理员摘要同口径。
	relayLog.TotalAttempts = 0
	// 粘性命中同理：它说明“网关把你分流到了上次那个渠道”，是调度事实而不是业务结果。
	relayLog.RouteStickyHit = false
	return relayLog
}

// RelayLogOmitContent clears bulky request/response bodies for list/stream
// payloads. Interactive pages only need metadata; full bodies load via
// RelayLogGetByID when an admin opens a detail dialog.
func RelayLogOmitContent(relayLog model.RelayLog) model.RelayLog {
	relayLog.RequestContent = ""
	relayLog.ResponseContent = ""
	// 真实出站请求体与 RequestContent 同级体量（上限 128KB）：列表/实时流只给
	// 元数据，正文留给详情弹窗，否则列表每行最多多背 128KB、导出可达 GB 级。
	relayLog.UpstreamRequestBody = ""
	// 调试详情（最多 48KB）同理：只在详情弹窗里取。
	relayLog.DebugInfo = nil
	relayLog.Attachments = nil
	relayLog.PendingAttachments = nil
	// 出站缓存断点摘要（cache_summary）只在管理员详情里看：列表/实时流每行都带
	// 8 个槽的位置字符串纯属浪费。🔴 attempts 切片可能与缓存/调用方共享，必须先
	// 复制再逐条清；原地改就是拿读取副作用去污染别人的对象。
	if relayLogAttemptsCarryCacheSummary(relayLog.Attempts) {
		attempts := make([]model.ChannelAttempt, len(relayLog.Attempts))
		copy(attempts, relayLog.Attempts)
		for i := range attempts {
			attempts[i].CacheSummary = nil
		}
		relayLog.Attempts = attempts
	}
	return relayLog
}

// relayLogAttemptsCarryCacheSummary 报告这行日志的 attempts 里是否真带了断点摘要。
// 没有摘要时 OmitContent 完全不动切片（不拷贝、不分配）。
func relayLogAttemptsCarryCacheSummary(attempts []model.ChannelAttempt) bool {
	for i := range attempts {
		if attempts[i].CacheSummary != nil {
			return true
		}
	}
	return false
}

// RelayLogGetByID loads one relay log by id for the admin detail dialog.
//
// 报告在返回前过一道退役清洗（见 withSanitizedAuditReport）：历史行里可能还带着已退役
// 探针的结论行，旧版本把整份报告直接下发了。
func RelayLogGetByID(ctx context.Context, id int64, scope *model.RelayLogScope) (*model.RelayLog, error) {
	if id == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	relayLogCacheLock.Lock()
	for i := range relayLogCache.n {
		if relayLogCache.slot(i).row.ID == id {
			item := relayLogCache.slot(i).row
			relayLogCacheLock.Unlock()
			if !relayLogMatchScope(item, scope) {
				return nil, gorm.ErrRecordNotFound
			}
			if scope != nil && scope.Redact {
				item = RelayLogRedact(item)
			} else if view, err := loadRelayLogDetailAttachments(ctx, item.ID); err == nil &&
				len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) > 0 {
				// 缓存命中的行没走 AfterFind；附件视图（含尚未 flush 的 deferred saved）在这里补齐。
				item.Attachments = &view
			}
			return withSanitizedAuditReport(&item), nil
		}
	}
	relayLogCacheLock.Unlock()
	var item model.RelayLog
	query := db.GetReadDB().WithContext(ctx).Where("id = ?", id)
	query = relayLogApplyScope(query, scope)
	if err := query.First(&item).Error; err != nil {
		return nil, err
	}
	if scope != nil && scope.Redact {
		item = RelayLogRedact(item)
	} else if err := RelayLogHydrateBodyPtr(ctx, &item); err != nil {
		return nil, err
	}
	return withSanitizedAuditReport(&item), nil
}

// withSanitizedAuditReport 把一条要下发的日志行上的检测报告过一道退役清洗。
//
// 只改传出去的这一份：DB 行不 UPDATE、缓存里的原副本也不动（两个调用点拿到的都是
// 值拷贝，上面一个从 relayLogCache 拷、一个从 GORM 拷），所以：
//   - 不清库、不重新评分，也没必要——下次读到的还是同一份原文；
//   - 写回（RelayLogMarkAudited）、降级清洗、导出等其他路径的行为一字不变。
//
// 清洗沿用检测任务详情的 SanitizeAuditReportJSON：去掉行为审计的退役探针条目，
// 保留 verdict/score/plain 与仍在使用的条目；hlwy_compare 和带 baseline_comparison
// 的报告不处理。空报告直接跳过。
func withSanitizedAuditReport(relayLog *model.RelayLog) *model.RelayLog {
	if relayLog == nil || relayLog.ModelAuditReport == "" {
		return relayLog
	}
	relayLog.ModelAuditReport = SanitizeAuditReportJSON(relayLog.ModelAuditReport)
	return relayLog
}

// RelayLogMarkAudited 把一次行为审计的结论钉回触发它的那一条日志行(先到先得)。
// 实现为单条 UPDATE, WHERE 限制 verdict 仍为空(NULL/" = 未检测): 被影响行数为 0 说明
// 已有更早的结论占了位(或行不存在), 视为"已有结论，不覆盖"，返回 nil 而不是报错。
// 语义与 behavior.Verdict 对齐: none/unknown/low/medium/high; reportJSON 是 behavior.ViewReport 的 JSON。
func RelayLogMarkAudited(ctx context.Context, logID int64, verdict string, score, findingN int, trigger, reportJSON string) error {
	if logID <= 0 {
		return nil
	}
	var affected int64
	if err := db.WriteExec(ctx, func(conn *gorm.DB) error {
		result := conn.Model(&model.RelayLog{}).
			Where("id = ? AND (model_audit_verdict IS NULL OR model_audit_verdict = '')", logID).
			Updates(map[string]any{
				"model_audit_verdict":   verdict,
				"model_audit_score":     score,
				"model_audit_finding_n": findingN,
				"model_audit_trigger":   trigger,
				"model_audit_report":    reportJSON,
			})
		affected = result.RowsAffected
		return result.Error
	}); err != nil {
		return err
	}
	// 库里改了，内存缓存里的同一行也必须跟着改 —— 否则详情接口会返回"没检测过"。
	//
	// 🔴 为什么这不是可有可无的优化：RelayLogGetByID **先扫 relayLogCache，命中就
	// 直接返回**（那条路径根本不碰数据库）。一段检测流程的实际顺序是
	// 「日志刚产生 → 进缓存 → 检测 → MarkAudited 写库」，此时这行**必然**还在缓存里，
	// 于是详情接口拿到的是没有 verdict、没有 report 的旧结构。
	// 用户看到的就是：点了检测，转圈结束，弹窗里徽标和明细还是空的；
	// 要等这行被挤出缓存（默认上限内可能几小时）或进程重启才会出现。
	//
	// 这里只在 RowsAffected>0 时同步：0 表示"库里已有更早的结论占位"，此时以库里
	// 的旧结论为准，缓存不能拿新值去覆盖它 —— 那会破坏"先到先得"语义。
	if affected > 0 {
		relayLogApplyAuditToCache(logID, verdict, score, findingN, trigger, reportJSON)
	}
	return nil
}

// relayLogApplyAuditToCache 把一次检测结论同步到内存缓存里的对应行。
//
// 只动缓存里那一份副本，不碰数据库（调用方已经写过了）。找不到就什么都不做：
// 说明这行不在缓存里，下次读取自然会走数据库拿到新值。
func relayLogApplyAuditToCache(logID int64, verdict string, score, findingN int, trigger, reportJSON string) {
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	for i := range relayLogCache.n {
		slot := relayLogCache.slot(i)
		if slot.row.ID != logID {
			continue
		}
		slot.row.ModelAuditVerdict = verdict
		slot.row.ModelAuditScore = score
		slot.row.ModelAuditFindingN = findingN
		slot.row.ModelAuditTrigger = trigger
		slot.row.ModelAuditReport = reportJSON
		updated := relayLogPendingBytesOf(slot.row)
		relayLogCache.bytes += updated - slot.bytes
		slot.bytes = updated
		if relayLogCache.bytes > relayLogPendingByteBudget {
			// The updated owner already exists in the DB. Keep other pending
			// rows rather than letting an oversized report block their flush.
			relayLogCache.removeAt(i)
		}
		return
	}
}

func relayLogPublicFailure(relayLog model.RelayLog) (int, string) {
	if relayLog.ErrorStatus <= 0 && relayLog.ErrorCode == "" && relayLog.Error == "" {
		return relayLog.ErrorStatus, relayLog.ErrorCode
	}
	return model.RelayLogPublicError(relayLog.ErrorStrategy, relayLog.ErrorStatus, relayLog.ErrorCode)
}

func RelayLogUserSummary(relayLog model.RelayLog) model.RelayLogUserSummary {
	publicStatus, publicCode := relayLogPublicFailure(relayLog)
	requested := userRequestModel(&relayLog)
	return model.RelayLogUserSummary{
		ID:                relayLog.ID,
		UserID:            relayLog.UserID,
		APIKeyID:          relayLog.APIKeyID,
		Time:              relayLog.Time,
		RequestEndpoint:   relayLog.RequestEndpoint,
		RequestPath:       relayLog.RequestPath,
		RequestSource:     relayLog.RequestSource,
		RequestModelName:  requested,
		RequestUserAgent:  relayLog.RequestUserAgent,
		RequestAPIKeyName: relayLog.RequestAPIKeyName,
		// Compatibility identity fields use the requested name, including empty historical names.
		ActualModelName:  requested,
		InputTokens:      relayLog.InputTokens,
		OutputTokens:     relayLog.OutputTokens,
		CacheHitTokens:   relayLog.CacheHitTokens,
		CacheWriteTokens: relayLog.CacheWriteTokens,
		CacheInputTokens: relayLog.CacheInputTokens,
		CacheHitRate:     relayLog.CacheHitRate,
		Ftut:             relayLog.Ftut,
		UseTime:          relayLog.UseTime,
		Cost:             relayLog.Cost,
		// 普通用户只看统一公开值（上游类失败 → 503 / service_unavailable），真实
		// error_status/error_code 只在管理员可见的 RelayLog 行里。request id 就是
		// 这条日志行的 ID，随摘要一起下发，用户拿它找客服/管理员能直接查到同一行。
		ErrorCode:   publicCode,
		ErrorStatus: publicStatus,
		// 重试轮次属于调度诊断：普通用户不下发（omitempty + 0），管理员日志保留真实值。
		TotalAttempts: 0,
		SessionKey:    relayLog.SessionKey,
		SessionSource: relayLog.SessionSource,
		// 粘性命中（route_sticky_hit）也是调度事实：它直接说明“网关把你分流到了哪个旧渠道”，
		// 与 round/attempts 同类。普通用户拿不到（B08），管理员日志行里保留真值。
		RouteStickyHit:     false,
		OutputIncomplete:   relayLog.OutputIncomplete,
		IsStream:           relayLog.IsStream,
		UsageSource:        relayLog.UsageSource,
		UsageMissingReason: relayLog.UsageMissingReason,
		AccessPlanSlug:     relayLog.AccessPlanSlug,
		AccessPlanName:     relayLog.AccessPlanName,
		BillingModel:       requested,
		BaseInputPrice:     relayLog.BaseInputPrice,
		BaseOutputPrice:    relayLog.BaseOutputPrice,
	}
}
