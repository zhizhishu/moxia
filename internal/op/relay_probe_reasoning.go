package op

import (
	"encoding/json"
	"strings"
)

// 日志被动探针：在**已有业务日志**上做零上游请求的硬事实校验。
//
// 设计边界（与既有被动观察一致，不放松）：
//   - 不新增任何上游请求，不读整段正文之外的东西，不复制业务正文进结论；
//   - 只产出"对不上的地方"，不产出"这是正品"；没有 verification/passed 枚举；
//   - 账算得平不等于模型真，只是"这一条没有可指出的矛盾"。
//
// 为什么这些检查值得做（参考项目读码结论）：
//   中转最常见的两类问题是"多收钱"和"换后端"。前者几乎总会在 token 三个数字上
//   留下加减法级别的痕迹；后者会在分词器口径上留下跨厂商的系统性偏差。
//   两者都不需要给上游发任何试探请求——用已经流过的流量就能算。

// requestHasReasoningEffort 报告请求是否**明确**要求思考。
//
// 只看字段在不在不够：effort=none / thinking.type=disabled / enable_thinking=false
// 都是显式关闭，把它们当意图会让不思考的请求白白跳过比值核对。所以这里按
// "显式开/显式关"两态判定，冲突时关闭优先（用户说别想，就别想）。
func requestHasReasoningEffort(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	var shape struct {
		ReasoningEffort  json.RawMessage `json:"reasoning_effort"`
		Reasoning        json.RawMessage `json:"reasoning"`
		Thinking         json.RawMessage `json:"thinking"`
		EnableThinking   json.RawMessage `json:"enable_thinking"`
		ThinkingBudget   json.RawMessage `json:"thinking_budget"`
		AdaptiveThinking json.RawMessage `json:"adaptive_thinking"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return false
	}
	return mergeReasoningIntent([]reasoningIntentSignal{
		effortIntent(shape.ReasoningEffort),
		objectIntent(shape.Reasoning),
		objectIntent(shape.Thinking),
		toggleIntent(shape.EnableThinking),
		budgetIntent(shape.ThinkingBudget),
		toggleIntent(shape.AdaptiveThinking),
	})
}

// reasoningIntentSignal 是"有没有明确表态"的两态结果：explicit=false 表示这个字段
// 没说话（缺失、空对象、类型认不出），不能拿它当"要思考"。
type reasoningIntentSignal struct {
	explicit bool
	on       bool
}

// mergeReasoningIntent：任一显式关闭 → 不思考（关闭优先）；否则任一显式开启 → 思考。
func mergeReasoningIntent(signals []reasoningIntentSignal) bool {
	on := false
	for _, s := range signals {
		if !s.explicit {
			continue
		}
		if !s.on {
			return false
		}
		on = true
	}
	return on
}

// effortIntent 解析 reasoning_effort：none/disabled/off/false/0 是关闭，
// 已知档位（minimal/low/medium/high/xhigh）是开启，认不出的值不表态。
func effortIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return reasoningIntentSignal{}
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "disabled", "off", "false", "0":
		return reasoningIntentSignal{explicit: true, on: false}
	case "minimal", "low", "medium", "high", "xhigh":
		return reasoningIntentSignal{explicit: true, on: true}
	}
	return reasoningIntentSignal{}
}

// objectIntent 解析 reasoning / thinking 对象：显式 disabled / enabled:false 是关闭，
// budget_tokens>0、enabled:true、type=enabled 是开启；空对象与认不出的键不表态。
func objectIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return reasoningIntentSignal{}
	}
	for _, key := range []string{"type", "effort"} {
		var s string
		if v, ok := obj[key]; ok && json.Unmarshal(v, &s) == nil {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "none", "disabled", "off", "false":
				return reasoningIntentSignal{explicit: true, on: false}
			}
		}
	}
	// enabled:false / enable_thinking:false 也是显式关闭，并且**优先于**同对象里的正向
	// 档位（关闭优先）。JSON null 不是关闭：null 只表示"没表态"，不许当成 false。
	for _, key := range []string{"enabled", "enable_thinking"} {
		if v, ok := obj[key]; ok {
			var b *bool
			if json.Unmarshal(v, &b) == nil && b != nil && !*b {
				return reasoningIntentSignal{explicit: true, on: false}
			}
		}
	}
	// 嵌套的正向档位（reasoning.effort = high / xhigh / minimal …）是明确要思考。
	if v, ok := obj["effort"]; ok {
		if sig := effortIntent(v); sig.explicit {
			return sig
		}
	}
	for _, key := range []string{"budget_tokens", "thinking_budget"} {
		if v, ok := obj[key]; ok {
			if sig := budgetIntent(v); sig.explicit && sig.on {
				return reasoningIntentSignal{explicit: true, on: true}
			}
		}
	}
	for _, key := range []string{"enabled", "enable_thinking"} {
		if v, ok := obj[key]; ok {
			var b *bool
			if json.Unmarshal(v, &b) == nil && b != nil && *b {
				return reasoningIntentSignal{explicit: true, on: true}
			}
		}
	}
	var typeName string
	if v, ok := obj["type"]; ok && json.Unmarshal(v, &typeName) == nil {
		switch strings.ToLower(strings.TrimSpace(typeName)) {
		case "enabled", "adaptive", "on", "true", "auto", "always":
			return reasoningIntentSignal{explicit: true, on: true}
		}
	}
	return reasoningIntentSignal{}
}

// toggleIntent 解析布尔开关：true 开启、false 关闭、null 与其它类型不表态。
func toggleIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var b *bool
	if err := json.Unmarshal(raw, &b); err != nil || b == nil {
		return reasoningIntentSignal{}
	}
	return reasoningIntentSignal{explicit: true, on: *b}
}

// budgetIntent 解析 token 预算：正数是开启、零是关闭、null/缺失/非数字不表态。
func budgetIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var n *float64
	if err := json.Unmarshal(raw, &n); err != nil || n == nil {
		return reasoningIntentSignal{}
	}
	return reasoningIntentSignal{explicit: true, on: *n > 0}
}
