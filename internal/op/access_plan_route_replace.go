package op

import (
	"context"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func AccessPlanUpdateRouteTargets(accessPlanID int, targets []model.AccessRouteTarget, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	var existingRules []model.AccessRouteRule
	if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Find(&existingRules).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	existingRuleByModel := make(map[string]model.AccessRouteRule, len(existingRules))
	for _, rule := range existingRules {
		existingRuleByModel[strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel))] = rule
	}

	var ruleIDs []int
	if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", plan.RouteProfileID).Pluck("id", &ruleIDs).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if len(ruleIDs) > 0 {
		if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
	}
	if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Delete(&model.AccessRouteRule{}).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}

	type routeBucket struct {
		rule         model.AccessRouteRule
		targets      []model.AccessRouteTarget
		seenChannels map[int]bool
	}
	buckets := make(map[string]*routeBucket)
	order := make([]string, 0)

	// 规则级 mode 只该有一个值：先扫出每个 request_model 桶里第一个**显式**传上来的 mode。
	// 不能只看第一条 target 的 mode —— 建桶时 normalizeAccessRouteRule 会把 0 定成
	// Failover(=优先填充/3)，而下面那条「桶里后来出现别的 mode 就覆盖」的分支因此永远
	// 不触发（死分支）。结果是：裸 API / 手写 JSON 只要同一 request_model 的第一条漏传
	// mode，后面显式传的分层轮询(6) 就被静默存成优先填充 —— 画布看着是分层，选路却按顺位。
	modeByKey := make(map[string]model.GroupMode)
	for _, target := range targets {
		cleanRequest := model.CleanOneMillionCapabilityModelName(strings.TrimSpace(target.RequestModel))
		cleanUpstream := model.CleanOneMillionCapabilityModelName(target.UpstreamModel)
		if cleanRequest == "" || target.ChannelID <= 0 || cleanUpstream == "" {
			continue
		}
		key := strings.ToLower(cleanRequest)
		if _, decided := modeByKey[key]; decided {
			continue
		}
		if target.Mode != 0 {
			modeByKey[key] = target.Mode
		}
	}

	for _, target := range targets {
		target.AccessPlanID = accessPlanID
		normalizeAccessRouteTarget(&target)
		requestModel := strings.TrimSpace(target.RequestModel)
		cleanRequest := model.CleanOneMillionCapabilityModelName(requestModel)
		if cleanRequest == "" || target.ChannelID <= 0 || target.UpstreamModel == "" {
			continue
		}
		key := strings.ToLower(cleanRequest)
		bucket, ok := buckets[key]
		if !ok {
			mode := modeByKey[key]
			if mode == 0 {
				if existing, ok := existingRuleByModel[key]; ok {
					mode = existing.Mode
				}
			}
			if mode == 0 {
				mode = model.GroupModeFillFirst
			}
			rule := model.AccessRouteRule{
				RouteProfileID:        plan.RouteProfileID,
				RequestModel:          cleanRequest,
				Mode:                  mode,
				BillingModelSource:    target.BillingModelSource,
				BillingModelOverride:  model.CleanOneMillionCapabilityModelName(target.BillingModelOverride),
				FallbackMode:          target.FallbackMode,
				SystemPromptOverride:  strings.TrimSpace(target.SystemPromptOverride),
				PromptOverrideMode:    target.PromptOverrideMode,
				PromptOverrideEnabled: target.PromptOverrideEnabled,
				PromptAudience:        target.PromptAudience,
			}
			// 整表保存会删掉重建规则。已有的请求模型沿用原来的系统提示词（方案页不再带），
			// 只有这次新加的请求模型才用请求里带的值。
			if existing, ok := existingRuleByModel[key]; ok {
				keepRulePrompt(&rule, existing)
			}
			normalizeAccessRouteRule(&rule)
			bucket = &routeBucket{
				rule:         rule,
				seenChannels: make(map[int]bool),
			}
			buckets[key] = bucket
			order = append(order, key)
		}

		if bucket.seenChannels[target.ChannelID] {
			continue
		}
		bucket.seenChannels[target.ChannelID] = true

		// 纯轮询(1) 强制并列 —— 它的选路本来就不看条目 Priority。
		// 分层轮询(6) 与优先填充(3) 都保留管理员设的数字（分层轮询数字越大越优先）。
		p := target.Priority
		if bucket.rule.Mode == model.GroupModeSpread {
			p = 1
		} else if p < 1 {
			p = 1
		}

		bucket.targets = append(bucket.targets, model.AccessRouteTarget{
			ChannelID:     target.ChannelID,
			UpstreamModel: target.UpstreamModel,
			Priority:      p,
			Weight:        target.Weight,
			Enabled:       target.Enabled,
		})
	}

	for _, key := range order {
		bucket := buckets[key]
		if bucket.rule.Mode == model.GroupModeSpread {
			bucket.rule.PriorityOverridden = false
		} else {
			// 分层轮询(6) 的数字是管理员显式设定的分层, 必须标 overridden, 否则同步会按
			// 自然顺序重排它。
			bucket.rule.PriorityOverridden = true
		}

		if err := tx.Create(&bucket.rule).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
		for i := range bucket.targets {
			bucket.targets[i].RouteRuleID = bucket.rule.ID
		}
		if len(bucket.targets) > 0 {
			disabled := disabledRouteTargetIndexes(bucket.targets)
			if err := tx.Create(&bucket.targets).Error; err != nil {
				tx.Rollback()
				return model.AccessPlan{}, err
			}
			if err := restoreDisabledRouteTargets(tx, bucket.targets, disabled); err != nil {
				tx.Rollback()
				return model.AccessPlan{}, err
			}
		}
	}
	// 方案页整表保存对成员表只做「加法」：先读回这个档的**全部存量成员**，再把这次真正落成
	// 目标行的渠道并进去。以前的写法是拿这次提交的渠道整表替换成员表，于是这次没出现在路由表
	// 里的成员 —— 停用的、已绑定但当前没有目标的、只服务别的请求模型的 —— 全被静默删掉，
	// 连带同步把它们的目标行一起清空。取消成员只属于成员选择入口（access_plan_member.go 的
	// AccessPlanUpdateMemberChannels）；路由整表保存只负责把本次新勾上的渠道补进来，空路由表
	// 保存因此也不再清空成员。
	existingMembers, err := accessPlanMemberChannelIDsTx(tx, plan.ID)
	if err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	memberChannels := make([]int, 0, len(existingMembers)+len(targets))
	for channelID := range existingMembers {
		memberChannels = append(memberChannels, channelID)
	}
	// 只并「合法」的新渠道：bucket.targets 已经是过滤/归一后的结果，被跳过的无效目标
	// （channel_id<=0、上游模型为空）不得因此混进成员表。
	for _, key := range order {
		for _, target := range buckets[key].targets {
			memberChannels = append(memberChannels, target.ChannelID)
		}
	}
	if err := replaceAccessPlanMembersTx(tx, plan.ID, memberChannels); err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if err := tx.Commit().Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(accessPlanID, ctx)
}
