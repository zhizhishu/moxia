package op

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
	"gorm.io/gorm"
)

func ChannelUpdate(req *model.ChannelUpdateRequest, ctx context.Context) (*model.Channel, error) {
	if req == nil {
		return nil, fmt.Errorf("channel update request is nil")
	}
	if req.PromptOverrideMode != nil && !model.ValidPromptOverrideMode(*req.PromptOverrideMode) {
		return nil, fmt.Errorf("invalid prompt override mode")
	}
	if req.PromptAudience != nil && (!model.ValidPromptAudience(*req.PromptAudience) || *req.PromptAudience == "") {
		return nil, fmt.Errorf("invalid prompt audience")
	}
	accessPlansRequested := req.AccessPlanIDs != nil
	if accessPlansRequested {
		lockPlanWrite()
		defer unlockPlanWrite()
	}
	var (
		wantPlanIDs   []int
		restored      bool
		plansChanged  bool
		resetRuntime  bool
		rotatedKeyIDs []int
		resetKeyIDs   []int
		nextGen       int
	)
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if accessPlansRequested {
			if err := lockAccessPlanGraphForChannelTx(tx, req.ID, *req.AccessPlanIDs); err != nil {
				return err
			}
		}
		oldChannel, err := lockChannelTx(tx, req.ID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("channel not found")
			}
			return err
		}
		revision, err := channelRevisionAfter(oldChannel, req.ExpectedRevision)
		if err != nil {
			return err
		}
		protection := oldChannel
		if err := protection.ApplyCircuitProtection(req); err != nil {
			return err
		}
		endpointChanged := channelEndpointIdentityChanged(oldChannel, req)
		credentialChanged, rotated, deleted := channelCredentialChanges(oldChannel, req)
		rotatedKeyIDs = append(append([]int(nil), rotated...), deleted...)
		nextGen = oldChannel.CredentialGeneration
		if credentialChanged {
			nextGen++
		}
		resetRuntime = endpointChanged
		if resetRuntime {
			for _, key := range oldChannel.Keys {
				resetKeyIDs = append(resetKeyIDs, key.ID)
			}
		}

		mappingChanged := req.ModelMapping != nil || req.ModelMappingAliasOnly != nil
		selectFields := []string{"config_revision", "credential_generation"}
		updates := model.Channel{
			ID:                   req.ID,
			ConfigRevision:       revision + 1,
			CredentialGeneration: nextGen,
		}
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
			return err
		}

		// Conditional CAS update: config_revision must still match the observed version.
		res := tx.Model(&model.Channel{}).
			Where("id = ? AND config_revision = ?", req.ID, revision).
			Select(selectFields).
			Updates(&updates)
		if res.Error != nil {
			return fmt.Errorf("failed to update channel: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrChannelRevisionConflict
		}

		if mappingChanged && len(oldChannel.ModelMappingAliasOnly) > 0 {
			var next model.Channel
			if err := tx.First(&next, req.ID).Error; err != nil {
				return err
			}
			if restored, err = restoreUnhiddenTargetsTx(tx, oldChannel, next); err != nil {
				return err
			}
		}

		oldKeysByID := make(map[int]model.ChannelKey, len(oldChannel.Keys))
		for _, key := range oldChannel.Keys {
			oldKeysByID[key.ID] = key
		}
		rotatedSet := make(map[int]bool, len(rotatedKeyIDs))
		for _, id := range rotatedKeyIDs {
			rotatedSet[id] = true
		}

		if len(req.KeysToDelete) > 0 {
			if err := tx.Where("id IN ? AND channel_id = ?", req.KeysToDelete, req.ID).Delete(&model.ChannelKey{}).Error; err != nil {
				return fmt.Errorf("failed to delete channel keys: %w", err)
			}
		}

		if len(req.KeysToUpdate) > 0 {
			for _, ku := range req.KeysToUpdate {
				keyUpdates := map[string]interface{}{}
				if ku.Enabled != nil {
					keyUpdates["enabled"] = *ku.Enabled
				}
				if ku.ChannelKey != nil {
					keyUpdates["channel_key"] = *ku.ChannelKey
					if old, ok := oldKeysByID[ku.ID]; ok && *ku.ChannelKey != old.ChannelKey {
						keyUpdates["credential_generation"] = nextGen
						keyUpdates["status_code"] = 0
						keyUpdates["last_use_time_stamp"] = 0
						keyUpdates["total_cost"] = 0
						keyUpdates["disabled_reason"] = ""
						keyUpdates["disabled_at"] = 0
						keyUpdates["last_auth_error_at"] = 0
					}
				}
				if ku.Remark != nil {
					keyUpdates["remark"] = *ku.Remark
				}
				if len(keyUpdates) == 0 {
					continue
				}
				if err := tx.Model(&model.ChannelKey{}).
					Where("id = ? AND channel_id = ?", ku.ID, req.ID).
					Updates(keyUpdates).Error; err != nil {
					return fmt.Errorf("failed to update channel key %d: %w", ku.ID, err)
				}
			}
		}

		if len(req.KeysToAdd) > 0 {
			newKeys := make([]model.ChannelKey, 0, len(req.KeysToAdd))
			for _, ka := range req.KeysToAdd {
				newKeys = append(newKeys, model.ChannelKey{
					ChannelID:            req.ID,
					CredentialGeneration: nextGen,
					Enabled:              ka.Enabled,
					ChannelKey:           ka.ChannelKey,
					Remark:               ka.Remark,
				})
			}
			if err := tx.Create(&newKeys).Error; err != nil {
				return fmt.Errorf("failed to create channel keys: %w", err)
			}
			disabledKeyIDs := make([]int, 0)
			for i, ka := range req.KeysToAdd {
				if !ka.Enabled {
					disabledKeyIDs = append(disabledKeyIDs, newKeys[i].ID)
				}
			}
			if err := persistDisabledAfterCreate(tx, &model.ChannelKey{}, disabledKeyIDs); err != nil {
				return fmt.Errorf("failed to create channel keys: %w", err)
			}
		}

		if resetRuntime {
			if err := tx.Model(&model.ChannelKey{}).
				Where("channel_id = ?", req.ID).
				Updates(map[string]interface{}{
					"status_code":         0,
					"last_use_time_stamp": 0,
					"total_cost":          0,
				}).Error; err != nil {
				return fmt.Errorf("failed to reset channel key runtime stats: %w", err)
			}
			if err := tx.Where("channel_id = ?", req.ID).Delete(&model.StatsChannel{}).Error; err != nil {
				return fmt.Errorf("failed to reset channel stats: %w", err)
			}
		} else if len(rotatedKeyIDs) > 0 {
			// Rotate only the targeted key's runtime accounting; sibling keys are untouched.
			if err := tx.Model(&model.ChannelKey{}).
				Where("id IN ? AND channel_id = ?", rotatedKeyIDs, req.ID).
				Updates(map[string]interface{}{
					"status_code":         0,
					"last_use_time_stamp": 0,
					"total_cost":          0,
				}).Error; err != nil {
				return fmt.Errorf("failed to reset rotated channel key runtime stats: %w", err)
			}
		}

		if accessPlansRequested {
			var added, removed []int
			wantPlanIDs, added, removed, err = channelUpdateAccessPlansTx(tx, req.ID, *req.AccessPlanIDs)
			if err != nil {
				return err
			}
			plansChanged = len(added) > 0 || len(removed) > 0
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if resetRuntime {
		resetChannelStatsStateS2(req.ID)
		resetIDs := append([]int(nil), resetKeyIDs...)
		resetIDs = append(resetIDs, rotatedKeyIDs...)
		clearChannelKeysDirty(resetIDs)
	} else if len(rotatedKeyIDs) > 0 {
		clearChannelKeysDirty(rotatedKeyIDs)
	}
	if err := channelRefreshCacheByID(req.ID, ctx); err != nil {
		markChannelSyncPending(req.ID, err)
	}
	notifyChannelCredentialRotated(req.ID, rotatedKeyIDs)
	if accessPlansRequested || restored || plansChanged {
		_ = runChannelPostCommitSync(ctx, req.ID, true)
	}
	channel, ok := channelCache.Get(req.ID)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	channel.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(channel.ModelMappingAliasOnly, channel.ModelMapping)
	if accessPlansRequested {
		channel.AccessPlanIDs = wantPlanIDs
		if channel.AccessPlanIDs == nil {
			channel.AccessPlanIDs = []int{}
		}
	} else {
		memberships, err := ChannelAccessPlanIDs(req.ID, ctx)
		if err != nil {
			return nil, err
		}
		channel.AccessPlanIDs = memberships
	}
	return &channel, nil
}
