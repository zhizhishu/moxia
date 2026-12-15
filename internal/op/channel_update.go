package op

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
	"gorm.io/gorm/clause"
)

func ChannelUpdate(req *model.ChannelUpdateRequest, ctx context.Context) (*model.Channel, error) {
	if req == nil {
		return nil, fmt.Errorf("channel update request is nil")
	}
	oldChannel, ok := channelCache.Get(req.ID)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	if req.PromptOverrideMode != nil && !model.ValidPromptOverrideMode(*req.PromptOverrideMode) {
		return nil, fmt.Errorf("invalid prompt override mode")
	}
	if req.PromptAudience != nil && (!model.ValidPromptAudience(*req.PromptAudience) || *req.PromptAudience == "") {
		return nil, fmt.Errorf("invalid prompt audience")
	}
	// 方案绑定：指针非 nil 才动（nil = 本次没提这个字段，库里的绑定一行不动）。
	// 校验放在这里、放在任何写之前：非法或不存在的方案 ID 必须让整次更新**零副作用**地失败，
	// 而不是先把渠道其它字段（连 key 的增删）写进库、再在最后一步报错。
	accessPlansRequested := req.AccessPlanIDs != nil
	var wantPlanIDs []int
	if accessPlansRequested {
		validated, err := channelValidateAccessPlanIDs(db.GetDB().WithContext(ctx), *req.AccessPlanIDs)
		if err != nil {
			return nil, err
		}
		wantPlanIDs = validated
	}
	protection := oldChannel
	if err := protection.ApplyCircuitProtection(req); err != nil {
		return nil, err
	}
	resetRuntimeStats := channelRuntimeIdentityChanged(oldChannel, req)

	tx := db.GetDB().WithContext(ctx).Begin()
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	// Compute the visibility delta from a locked row, never a stale cache value.
	mappingChanged := req.ModelMapping != nil || req.ModelMappingAliasOnly != nil
	if mappingChanged {
		var current model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, req.ID).Error; err != nil {
			tx.Rollback()
			return nil, err
		}
		oldChannel = current
	}

	var selectFields []string
	updates := model.Channel{ID: req.ID}

	if req.Name != nil {
		selectFields = append(selectFields, "name")
		updates.Name = *req.Name
	}
	if req.Type != nil {
		selectFields = append(selectFields, "type")
		updates.Type = *req.Type
	}
	if req.Enabled != nil {
		selectFields = append(selectFields, "enabled")
		updates.Enabled = *req.Enabled
	}
	if req.Priority != nil {
		selectFields = append(selectFields, "priority")
		updates.Priority = *req.Priority
	}
	if req.BaseUrls != nil {
		selectFields = append(selectFields, "base_urls")
		updates.BaseUrls = *req.BaseUrls
	}
	nextType := oldChannel.Type
	if req.Type != nil {
		nextType = *req.Type
	}
	rawSelectedModels := []string(nil)
	if req.Model != nil && req.SelectedModels == nil {
		selectFields = append(selectFields, "model")
		updates.Model = *req.Model
		rawSelectedModels = append(rawSelectedModels, xstrings.SplitTrimCompact(",", *req.Model)...)
	}
	if req.CustomModel != nil && req.SelectedModels == nil {
		selectFields = append(selectFields, "custom_model")
		updates.CustomModel = *req.CustomModel
		rawSelectedModels = append(rawSelectedModels, xstrings.SplitTrimCompact(",", *req.CustomModel)...)
	}
	if req.SelectedModels != nil {
		rawSelectedModels = append(rawSelectedModels, *req.SelectedModels...)
		selected := model.NormalizeChannelModelNames(*req.SelectedModels)
		selectFields = append(selectFields, "selected_models", "model", "custom_model")
		updates.SelectedModels = selected
		updates.Model = strings.Join(selected, ",")
		updates.CustomModel = ""
	} else if req.Model != nil || req.CustomModel != nil {
		selected := channelSelectionAfterLegacyUpdate(oldChannel, req)
		selectFields = append(selectFields, "selected_models")
		updates.SelectedModels = selected
	}
	if req.DiscoveredModels != nil {
		selectFields = append(selectFields, "discovered_models")
		updates.DiscoveredModels = model.NormalizeChannelModelNames(*req.DiscoveredModels)
	}
	if req.AnthropicContext1M != nil {
		selectFields = append(selectFields, "anthropic_context_1m")
		updates.AnthropicContext1M = *req.AnthropicContext1M
	} else if nextType == outbound.OutboundTypeAnthropic && model.ModelNamesWantAnthropicContext1M(rawSelectedModels) {
		selectFields = append(selectFields, "anthropic_context_1m")
		updates.AnthropicContext1M = true
	}
	if req.RedactEnabled != nil {
		selectFields = append(selectFields, "redact_enabled")
		updates.RedactEnabled = *req.RedactEnabled
	}
	if req.RedactFlags != nil {
		selectFields = append(selectFields, "redact_flags")
		updates.RedactFlags = model.NormalizeRedactFlags(*req.RedactFlags)
	}
	if req.ThinkingToContent != nil {
		selectFields = append(selectFields, "thinking_to_content")
		updates.ThinkingToContent = *req.ThinkingToContent
	}
	// 能力位：nil = 本次没有提到这个字段（存量前端不发它），保持库里原值不动。
	// 传 [] 是显式清空（回到"只接聊天"，即按渠道类型判定的存量语义）。
	if req.Capabilities != nil {
		selectFields = append(selectFields, "capabilities")
		updates.Capabilities = *req.Capabilities
	}
	if req.MaxConcurrent != nil {
		selectFields = append(selectFields, "max_concurrent")
		updates.MaxConcurrent = *req.MaxConcurrent
	}
	if req.RPMLimit != nil {
		selectFields = append(selectFields, "rpm_limit")
		updates.RPMLimit = *req.RPMLimit
	}
	if req.TPMLimit != nil {
		selectFields = append(selectFields, "tpm_limit")
		updates.TPMLimit = *req.TPMLimit
	}
	if req.QueueSize != nil {
		// 指针语义：显式 0 必须真的落库（Updates(struct) 会跳过零值）。
		selectFields = append(selectFields, "queue_size")
		updates.QueueSize = *req.QueueSize
	}
	if req.QueueTimeoutMs != nil {
		selectFields = append(selectFields, "queue_timeout_ms")
		updates.QueueTimeoutMs = *req.QueueTimeoutMs
	}
	if req.KeySelectStrategy != nil {
		selectFields = append(selectFields, "key_select_strategy")
		updates.KeySelectStrategy = *req.KeySelectStrategy
	}
	if req.CircuitMode != nil || req.DisableCircuitBreaker != nil {
		selectFields = append(selectFields, "circuit_mode", "disable_circuit_breaker")
		updates.CircuitMode, updates.DisableCircuitBreaker = protection.CircuitMode, protection.DisableCircuitBreaker
	}
	if req.MaxRestSeconds != nil {
		selectFields = append(selectFields, "max_rest_seconds")
		updates.MaxRestSeconds = protection.MaxRestSeconds
	}
	if req.ProbeEnabled != nil {
		// 指针语义：显式 false 必须真的落库（把一个已经打开的渠道关掉）。
		// 与上面几条同理走 Select：Updates(struct) 会跳过零值，而那正是“关闭”。
		selectFields = append(selectFields, "probe_enabled")
		updates.ProbeEnabled = *req.ProbeEnabled
	}
	if req.ProbeDailyCap != nil {
		selectFields = append(selectFields, "probe_daily_cap")
		updates.ProbeDailyCap = *req.ProbeDailyCap
	}
	if req.ProbeMaxFailures != nil {
		selectFields = append(selectFields, "probe_max_failures")
		updates.ProbeMaxFailures = *req.ProbeMaxFailures
	}
	if req.ProbeModel != nil {
		selectFields = append(selectFields, "probe_model")
		updates.ProbeModel = *req.ProbeModel
	}
	if req.RaceMode != nil {
		selectFields = append(selectFields, "race_mode")
		updates.RaceMode = *req.RaceMode
	}
	if req.RaceKeyConcurrency != nil {
		selectFields = append(selectFields, "race_key_concurrency")
		updates.RaceKeyConcurrency = *req.RaceKeyConcurrency
	}
	if req.RaceDelayMs != nil {
		selectFields = append(selectFields, "race_delay_ms")
		updates.RaceDelayMs = *req.RaceDelayMs
	}
	if req.Proxy != nil {
		selectFields = append(selectFields, "proxy")
		updates.Proxy = *req.Proxy
	}
	if req.AutoSync != nil {
		selectFields = append(selectFields, "auto_sync")
		updates.AutoSync = *req.AutoSync
	}
	if req.CustomHeader != nil {
		selectFields = append(selectFields, "custom_header")
		updates.CustomHeader = *req.CustomHeader
	}
	if req.Cloak != nil {
		selectFields = append(selectFields, "cloak")
		updates.Cloak = *req.Cloak
	}
	if req.ChannelProxy != nil {
		selectFields = append(selectFields, "channel_proxy")
		updates.ChannelProxy = req.ChannelProxy
	}
	if req.ParamOverride != nil {
		selectFields = append(selectFields, "param_override")
		updates.ParamOverride = req.ParamOverride
	}
	if req.SystemPromptOverride != nil {
		selectFields = append(selectFields, "system_prompt_override")
		updates.SystemPromptOverride = *req.SystemPromptOverride
	}
	if req.PromptOverrideMode != nil {
		mode := *req.PromptOverrideMode
		if model.IsLegacyPromptOverrideMode(mode) && req.PromptOverrideEnabled == nil {
			// Old client without the switch: a legacy mode meant "on" whenever there is text.
			text := oldChannel.SystemPromptOverride
			if req.SystemPromptOverride != nil {
				text = *req.SystemPromptOverride
			}
			enabled := model.PromptOverrideActive(false, mode, text)
			req.PromptOverrideEnabled = &enabled
		}
		selectFields = append(selectFields, "prompt_override_mode")
		updates.PromptOverrideMode = model.NormalizePromptOverrideMode(mode)
	}
	if req.PromptOverrideEnabled != nil {
		selectFields = append(selectFields, "prompt_override_enabled")
		updates.PromptOverrideEnabled = *req.PromptOverrideEnabled
	}
	if req.PromptAudience != nil {
		selectFields = append(selectFields, "prompt_audience")
		updates.PromptAudience = *req.PromptAudience
	}
	if req.MatchRegex != nil {
		selectFields = append(selectFields, "match_regex")
		updates.MatchRegex = req.MatchRegex
	}
	if mappingChanged {
		mapping, aliasOnly := oldChannel.ModelMapping, oldChannel.ModelMappingAliasOnly
		if req.ModelMapping != nil {
			selectFields = append(selectFields, "model_mapping")
			mapping = model.NormalizeModelMapping(*req.ModelMapping)
			updates.ModelMapping = mapping
		}
		if req.ModelMappingAliasOnly != nil {
			aliasOnly = *req.ModelMappingAliasOnly
		}
		selectFields = append(selectFields, "model_mapping_alias_only")
		updates.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(aliasOnly, mapping)
	}
	if req.OpenAIChatPath != nil {
		selectFields = append(selectFields, "open_ai_chat_path")
		updates.OpenAIChatPath = *req.OpenAIChatPath
	}
	if req.OpenAIModelsPath != nil {
		selectFields = append(selectFields, "open_ai_models_path")
		updates.OpenAIModelsPath = *req.OpenAIModelsPath
	}
	if req.OpenAIEmbeddingsPath != nil {
		selectFields = append(selectFields, "open_ai_embeddings_path")
		updates.OpenAIEmbeddingsPath = *req.OpenAIEmbeddingsPath
	}
	if req.OpenAIImagesPath != nil {
		selectFields = append(selectFields, "open_ai_images_path")
		updates.OpenAIImagesPath = *req.OpenAIImagesPath
	}
	if req.OpenAIVideosPath != nil {
		selectFields = append(selectFields, "open_ai_videos_path")
		updates.OpenAIVideosPath = *req.OpenAIVideosPath
	}
	if req.OpenAITasksPath != nil {
		selectFields = append(selectFields, "open_ai_tasks_path")
		updates.OpenAITasksPath = *req.OpenAITasksPath
	}
	if req.BatchImage != nil {
		// 显式 Select 这一列，理由同上面几条：GORM 的 Updates(struct) 会跳过零值，
		// 而"把批处理配置清空"恰恰就是把它变成零值。Select 之后零值也会真的写进去。
		selectFields = append(selectFields, "batch_image")
		updates.BatchImage = req.BatchImage
	}

	// 排队旋钮是跨字段配置（QueueSize>0 需要 MaxConcurrent>0），只看本次 patch 会误判，
	// 所以按「库里的老行 + 本次 patch」的合并结果整条校验。
	if err := validateChannelQueueAfterUpdate(oldChannel, req); err != nil {
		tx.Rollback()
		return nil, err
	}

	// 只有当有字段需要更新时才执行 UPDATE
	if len(selectFields) > 0 {
		if err := tx.Model(&model.Channel{}).Where("id = ?", req.ID).Select(selectFields).Updates(&updates).Error; err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to update channel: %w", err)
		}
	}

	var restored bool
	if mappingChanged && len(oldChannel.ModelMappingAliasOnly) > 0 {
		var next model.Channel
		if err := tx.First(&next, req.ID).Error; err != nil {
			tx.Rollback()
			return nil, err
		}
		var err error
		if restored, err = restoreUnhiddenTargetsTx(tx, oldChannel, next); err != nil {
			tx.Rollback()
			return nil, err
		}
	}

	// 删除 keys
	if len(req.KeysToDelete) > 0 {
		if err := tx.Where("id IN ? AND channel_id = ?", req.KeysToDelete, req.ID).Delete(&model.ChannelKey{}).Error; err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to delete channel keys: %w", err)
		}
	}

	// 更新 keys（逐条，只更新提供的字段）
	if len(req.KeysToUpdate) > 0 {
		for _, ku := range req.KeysToUpdate {
			updates := map[string]interface{}{}
			if ku.Enabled != nil {
				updates["enabled"] = *ku.Enabled
			}
			if ku.ChannelKey != nil {
				updates["channel_key"] = *ku.ChannelKey
			}
			if ku.Remark != nil {
				updates["remark"] = *ku.Remark
			}
			if len(updates) == 0 {
				continue
			}
			if err := tx.Model(&model.ChannelKey{}).
				Where("id = ? AND channel_id = ?", ku.ID, req.ID).
				Updates(updates).Error; err != nil {
				tx.Rollback()
				return nil, fmt.Errorf("failed to update channel key %d: %w", ku.ID, err)
			}
		}
	}

	// 新增 keys
	if len(req.KeysToAdd) > 0 {
		newKeys := make([]model.ChannelKey, 0, len(req.KeysToAdd))
		for _, ka := range req.KeysToAdd {
			newKeys = append(newKeys, model.ChannelKey{
				ChannelID:  req.ID,
				Enabled:    ka.Enabled,
				ChannelKey: ka.ChannelKey,
				Remark:     ka.Remark,
			})
		}
		if err := tx.Create(&newKeys).Error; err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to create channel keys: %w", err)
		}
		disabledKeyIDs := make([]int, 0)
		for i, ka := range req.KeysToAdd {
			if !ka.Enabled {
				disabledKeyIDs = append(disabledKeyIDs, newKeys[i].ID)
			}
		}
		if err := persistDisabledAfterCreate(tx, &model.ChannelKey{}, disabledKeyIDs); err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to create channel keys: %w", err)
		}
	}

	if resetRuntimeStats {
		if err := tx.Model(&model.ChannelKey{}).
			Where("channel_id = ?", req.ID).
			Updates(map[string]interface{}{
				"status_code":         0,
				"last_use_time_stamp": 0,
				"total_cost":          0,
			}).Error; err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to reset channel key runtime stats: %w", err)
		}
		if err := tx.Where("channel_id = ?", req.ID).Delete(&model.StatsChannel{}).Error; err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to reset channel stats: %w", err)
		}
	}

	if err := tx.Commit().Error; err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	if resetRuntimeStats {
		resetStatsChannelCache(req.ID)
	}

	// 刷新缓存并返回最新数据
	if err := channelRefreshCacheByID(req.ID, ctx); err != nil {
		return nil, err
	}

	if restored {
		if err := accessPlanRefreshCache(ctx); err != nil {
			return nil, err
		}
	}
	channel, _ := channelCache.Get(req.ID)
	channel.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(channel.ModelMappingAliasOnly, channel.ModelMapping)
	// 方案绑定放在渠道自身的写入与缓存刷新之后：绑定同步（AccessPlanSyncEnabledChannels）
	// 靠 channelCache 判断这条渠道存不存在、启没启用、服务哪些模型，必须已经是最新值（刚把
	// 渠道停用的那次 PATCH 不能拿旧快照的 enabled=true 去补目标行）。
	if accessPlansRequested {
		bound, err := ChannelUpdateAccessPlans(req.ID, wantPlanIDs, ctx)
		if err != nil {
			return nil, err
		}
		channel.AccessPlanIDs = bound
	} else {
		// 没提这个字段：读回库里现有的绑定。读失败按本函数既有的「提交后出错就回错」约定
		// 处理（与上面绑定分支一致）——不能编一个 [] 冒充「这个渠道没有绑定」。
		memberships, err := ChannelAccessPlanIDs(req.ID, ctx)
		if err != nil {
			return nil, err
		}
		channel.AccessPlanIDs = memberships
	}
	// 响应里的 access_plan_ids 已经按 SQL 真值填好；底层渠道行由上面的
	// channelRefreshCacheByID 负责，这里不再回写缓存（渠道可能在开头那次忽略错误的
	// cacheGet 与此刻之间被并发删掉，回写会把一条已删渠道的旧值重新发布成缓存条目）。
	return &channel, nil
}
