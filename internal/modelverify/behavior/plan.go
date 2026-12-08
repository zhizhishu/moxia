package behavior

// ProbePlan 是检测前给前端看的"这一项会发几次、能不能跑"——数字必须来自
// 真实实现，不许前端猜。
type ProbePlan struct {
	ID            ProbeID `json:"id"`
	Requests      int     `json:"requests"`
	Applicable    bool    `json:"applicable"`
	SkipReason    string  `json:"skip_reason,omitempty"`
	ReferenceOnly bool    `json:"reference_only,omitempty"`
	Advanced      bool    `json:"advanced,omitempty"`
}

// PlannedRequests 返回探针"打算发几次请求"。数字来自真实实现：
//
//	liveness = 1
//	token_delta = 2（基准 + 加长）
//	fingerprint = 6（三道题 + 最多三次补采，即整轮上限）
//
// 数字必须是真实实现的上界：界面拿它当进度分母，预算也按它预扣。
// 退役探针一律 0：不再注册，也就没有计划请求。
func PlannedRequests(id ProbeID) int {
	switch id {
	case ProbeLiveness:
		return 1
	case ProbeTokenDelta:
		return 2
	case ProbeFingerprint:
		// 三道固定题 + 整轮补采额度（见 fingerprint_refill*, 坏样本才真花）。
		return fingerprintChallenges + fingerprintRefillBudget
	default:
		return 0
	}
}

// AllProbeIDs 按展示顺序返回全部探针（含默认关闭的指纹项）。
func AllProbeIDs() []ProbeID {
	return []ProbeID{
		ProbeLiveness,
		ProbeTokenDelta,
		ProbeFingerprint,
	}
}

// QuickProbeIDs 是"快速"方案（= 默认集合）：连通 + 用量差分。
func QuickProbeIDs() []ProbeID {
	return []ProbeID{ProbeLiveness, ProbeTokenDelta}
}

// FullProbeIDs 是"全面"方案：在快速集合上再加统计指纹。
func FullProbeIDs() []ProbeID {
	return []ProbeID{
		ProbeLiveness,
		ProbeTokenDelta,
		ProbeFingerprint,
	}
}

// PlanFor 按渠道协议与型号，给出每项检查的适用性与请求数。
// protocol 用 ProbeSender.Protocol() 同口径（anthropic-messages / openai-chat / …）。
//
// 现存三项对所有协议/型号都适用：已经没有按协议/型号灰掉的检查项了。
// ReferenceOnly/Advanced 字段保留以兼容既有 JSON，恒为 false。
func PlanFor(protocol, model string) []ProbePlan {
	out := make([]ProbePlan, 0, len(AllProbeIDs()))
	for _, id := range AllProbeIDs() {
		out = append(out, ProbePlan{
			ID:         id,
			Requests:   PlannedRequests(id),
			Applicable: true,
		})
	}
	return out
}

// SumPlannedRequests 合计一组探针的计划请求数（不适用的按 0）。
func SumPlannedRequests(plan []ProbePlan, ids []ProbeID) int {
	want := make(map[ProbeID]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	total := 0
	for _, p := range plan {
		if _, ok := want[p.ID]; !ok {
			continue
		}
		if !p.Applicable {
			continue
		}
		total += p.Requests
	}
	return total
}
