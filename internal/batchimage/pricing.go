package batchimage

import (
	"context"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 批量出图的计价：设置页的「每条成功图片价格」 × 用户档位（访问计划计费档）的倍率。
//
// 【为什么必须乘倍率】倍率写在**请求绑定的访问计划**的计费档上，转发路径按
// FinalMultiplier = DefaultMultiplier × ModelMultiplier 缩放（与
// internal/relay/metrics_billing.go 的 buildBillingSnapshot 同一口径）。批量出图原来
// 只拿设置页单价计价，等于 VIP/SVIP 用户走批量出图就绕过了自己的档，按基础价出图。
//
// 【档位从哪来】提交那一刻由 handler 把这次请求解析出的档随 SubmitInput 传进来
// （heldRequestAccessPlan：中间件在鉴权出口解析过的那一份，或按严格口径现解），
// 请求点名的方案头（X-Moxia-Plan）因此照样生效。只有调用方没传档时（内部直调、测试）
// 才自己按 op.AccessPlanSelectStrict 解析这把 Key 的主档——与 relay 转发路径同一个
// 解析函数、同一严格口径。
//
// 【失败方向】解析不出来一律按 1.0：倍率是用来加价的，解析失败就当没加价。

// batchImageUnitPrice 返回提交那一刻要冻结的单价 = 基础单价 × 档位最终倍率。
func batchImageUnitPrice(ctx context.Context, plan *model.AccessPlan, apiKeyID int, billingModel string, base float64) float64 {
	if base <= 0 {
		// 0 = 不计费（设置页没配价）：乘任何倍率都还是 0。
		return 0
	}
	return base * batchImageBillingMultiplier(ctx, plan, apiKeyID, billingModel)
}

// batchImageBillingMultiplier 是这一单最终生效的 DefaultMultiplier × ModelMultiplier。
func batchImageBillingMultiplier(ctx context.Context, plan *model.AccessPlan, apiKeyID int, billingModel string) float64 {
	if plan == nil {
		// 调用方没传档（内部直调）：按 Key 主档解析，与 relay 转发路径同源。
		resolved, err := op.AccessPlanSelectStrict(apiKeyID, "", ctx)
		if err != nil || resolved == nil {
			log.Debugf("batch image: resolve access plan of key %d failed, pricing at 1.0: %v", apiKeyID, err)
			return 1
		}
		plan = resolved
	}
	if plan.BillingProfile == nil {
		return 1
	}
	multiplier := plan.BillingProfile.DefaultMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	return multiplier * batchImageModelMultiplier(plan.BillingProfile.ModelRules, billingModel)
}

// batchImageModelMultiplier 与 internal/relay/metrics_billing.go 的 billingModelMultiplier
// 同一口径：只认启用的、模型名（忽略大小写与首尾空白）对得上的那一条，没有就是 1。
func batchImageModelMultiplier(rules []model.AccessBillingModelRule, billingModel string) float64 {
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(rule.ModelName), strings.TrimSpace(billingModel)) {
			if rule.Multiplier > 0 {
				return rule.Multiplier
			}
			return 1
		}
	}
	return 1
}

// countOutputs 数这一批最多会出多少张图（用于预扣）。
//
// 预扣张数与单价合成一笔钱，所以和计价放在同一个文件；service.go 因此守住 662 行。
func countOutputs(items []SubmitItem) int {
	total := 0
	for _, item := range items {
		if item.OutputCount > 0 {
			total += item.OutputCount
			continue
		}
		total++
	}
	return total
}
