package middleware

import "github.com/zhizhishu/moxia/internal/model"

// 方案层与全站默认层的构造（原先写在 request_limit.go 的 resolveRequestLimit 里，见那边的
// 三层优先级）。为什么要挪出来：request_limit.go 有 archguard 1366 行上限，而「哪一档 0 跟随
// 全站默认」这条知识变长以后，跟用户层构造（request_limit_tpm.go 的 userRequestLimitLayer）
// 放在一起看才不会走样。
//
// 四档口径（请求数 / 成功数 / TPM / 最大并发）在两层里的规矩是同一条：
// 方案里 > 0 的那一项覆盖全站默认，<= 0 的那一项跟随全站默认；四项都 <= 0 = 这个方案没覆盖。

// planRequestLimitLayer 构造「方案覆盖」那一层。ok=false 表示这个方案一项都没覆盖（或者干脆
// 没有方案语义），调用方落到全站默认那一层。
func planRequestLimitLayer(plan *model.AccessPlan, global model.RequestLimitConfig, globalWindow int) (requestLimitLayer, bool) {
	if plan == nil || plan.ID <= 0 {
		return requestLimitLayer{}, false
	}
	override := model.RequestLimitLayerCounts{
		Requests:      plan.RequestLimitRequests,
		Success:       plan.RequestLimitSuccess,
		TPM:           plan.RequestLimitTPM,
		MaxConcurrent: plan.RequestLimitMaxConcurrent,
	}
	if !override.Overrides() {
		return requestLimitLayer{}, false
	}
	layer := requestLimitLayer{
		label:         "plan " + plan.DisplayName,
		windowMinutes: globalWindow,
		maxRequests:   override.Requests,
		maxSuccess:    override.Success,
		maxTPM:        override.TPM,
		maxConcurrent: override.MaxConcurrent,
	}
	if layer.maxRequests <= 0 {
		layer.maxRequests = global.MaxRequests
	}
	if layer.maxSuccess <= 0 {
		layer.maxSuccess = global.MaxSuccess
	}
	if layer.maxTPM <= 0 {
		layer.maxTPM = global.MaxTPM
	}
	if layer.maxConcurrent <= 0 {
		layer.maxConcurrent = global.MaxConcurrent
	}
	return layer, true
}

// siteRequestLimitLayer 构造「全站默认」那一层：四档上限原样照搬（0 = 这一项不限）。
func siteRequestLimitLayer(global model.RequestLimitConfig, globalWindow int) requestLimitLayer {
	return requestLimitLayer{
		label:         "site default",
		windowMinutes: globalWindow,
		maxRequests:   global.MaxRequests,
		maxSuccess:    global.MaxSuccess,
		maxTPM:        global.MaxTPM,
		maxConcurrent: global.MaxConcurrent,
	}
}
