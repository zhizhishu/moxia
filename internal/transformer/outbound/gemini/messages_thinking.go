package gemini

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/mime"
)

// Helper functions

// reasoningToThinkingBudget maps reasoning effort levels to thinking budget in tokens
// https://ai.google.dev/gemini-api/docs/thinking
//
// The second return value reports whether the effort maps onto a real budget at
// all. Unknown efforts must NOT fall back to -1: in Gemini's semantics -1 means
// "dynamic, model decides", so sending it silently erases the caller's intent —
// a client asking for max would reach the upstream asking for nothing specific.
// Gemini 的 thinkingBudget 量级与 Anthropic 不同：Gemini 这边 32768 就到顶了，
// 而共享表（model.EffortBudget）是按 Anthropic 定的，high 就已是 32768、max 到 64000。
//
// 直接把共享表的数字搬过来会让档位阶梯整体塌平（high/xhigh/max 全撞上限、
// 变成一个值），那是把一个 bug 换成另一个 bug。所以这里保留 Gemini 自己的
// 量级，只把**档位语义**接到共享表：某个 effort 属于第几档、是否已知，
// 一律问 EffortBudget，不再由本文件另行判断。
const (
	geminiBudgetLow    = 1024
	geminiBudgetMedium = 4096
	geminiBudgetHigh   = 24576
	// Gemini 侧上限**分型号**，不是一个 32768 通吃。
	//
	// 依据（参考项目 registry/models/models.json，抄它不猜）：
	//   gemini-2.5-pro   thinking.max = 32768
	//   gemini-2.5-flash thinking.max = 24576  (且 zero_allowed=true)
	//
	// 曾经这里只有一个 32768，于是 xhigh/max 在 flash 上会发 32768 —— 超出上游
	// 允许的上限，请求直接 400；用户看到的是"想开高思考就报错"，而不是像 pro 上
	// 那样正常工作。
	geminiBudgetTopPro   = 32768
	geminiBudgetTopFlash = 24576
)

// geminiBudgetCeiling 返回该模型允许的最大 thinkingBudget。
//
// 只有 Pro 系列能吃 32768；其余（flash / flash-lite / 未知）一律按 24576 保守取值——
// 发小了只是思考少一点，发大了是 400 直接失败，两个方向的代价不对称。
func geminiBudgetCeiling(modelName string) int32 {
	name := strings.ToLower(modelName)
	if strings.Contains(name, "pro") {
		return geminiBudgetTopPro
	}
	return geminiBudgetTopFlash
}

// reasoningToThinkingBudget 把推理强度换算成 Gemini 的 thinkingBudget。
//
// 分工：**哪些档位存在、谁比谁强**由 model.EffortBudget 决定（单一真源）；
// **每一档在 Gemini 上具体给多少 token** 由本文件的量级决定。
// 曾经这两件事都在本文件里手写，导致同一个 effort 在 Anthropic 与 Gemini
// 两条出站路径上强度不一致，且新增档位时要改两处、漏一处就静默降级。
func reasoningToThinkingBudget(effort string, modelName string) (int32, bool) {
	// 🔴 必须走 CanonicalEffort：它会剥分隔符**并归并同义别名**。
	// 只用 TrimSpace+ToLower 会漏掉别名表——客户端写 "x-high" / "extra-high" /
	// "very-high" 时，下面的 EffortBudget 查表查不到，于是整个 thinkingConfig
	// 被丢掉（思考直接关掉），而不是像用户期望的那样降到 xhigh。
	// GLM 早就走共享判据了，Gemini 是最后一处手写。
	key := model.CanonicalEffort(effort)
	if key == "" {
		return 0, false
	}
	// 明确不支持的档位：不开思考。与模型是否认识无关，是产品决定。
	switch key {
	case "minimal", "none":
		return 0, false
	}
	if _, known := model.EffortBudget[key]; !known {
		// 未知档位保持"不发 thinkingConfig"，不猜。
		return 0, false
	}
	switch key {
	case "low":
		return geminiBudgetLow, true
	case "medium":
		return geminiBudgetMedium, true
	case "high":
		return geminiBudgetHigh, true
	default:
		// xhigh / max，以及将来任何比 high 更强的档位：都顶到该模型的上限。
		// 用 default 而不是把 xhigh/max 写死，新增档位不必再回来改这里。
		//
		// 上限按型号取（见 geminiBudgetCeiling）：flash 只到 24576，发 32768 会 400。
		return geminiBudgetCeiling(modelName), true
	}
}

// geminiThinkingLevel returns the effort only when it is a valid Gemini
// thinkingLevel enum (low/medium/high, case-insensitive); any other effort
// (minimal/none/xhigh/max/…) yields "" so an invalid enum is never sent (the
// ThinkingLevel field is omitempty, so an empty value is simply dropped).
//
// This is correct and must stay: max has no Gemini enum, so it is expressed
// through thinkingBudget above, never through an invented level string.
func geminiThinkingLevel(effort string) string {
	switch level := strings.ToLower(strings.TrimSpace(effort)); level {
	case "low", "medium", "high":
		return level
	default:
		return ""
	}
}

// geminiFourFamily recognizes the wire model, not the client's route alias.
// Keep the version qualifier intact: a -high/-xhigh suffix is not itself a
// reasoning-effort instruction. Gemini 4 accepts only thinkingLevel; sending
// thinkingBudget is a hard 400 (unlike the older Gemini 2.5 API).
func geminiFourFamily(modelName string) string {
	name := strings.ToLower(strings.TrimSpace(modelName))
	if index := strings.LastIndexByte(name, '/'); index >= 0 {
		name = name[index+1:]
	}
	for _, family := range []string{"argon", "carbon", "hydrogen", "neon"} {
		prefix := "gemini-4-" + family
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			return family
		}
	}
	return ""
}

func geminiThreeOrFour(modelName string) bool {
	if geminiFourFamily(modelName) != "" || model.IsNanoBanana3(modelName) {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(modelName))
	if index := strings.LastIndexByte(name, '/'); index >= 0 {
		name = name[index+1:]
	}
	return strings.HasPrefix(name, "gemini-3.") || strings.HasPrefix(name, "gemini-3-")
}

// Modern Gemini models must not receive thinkingLevel and thinkingBudget
// together. Gemini 4 rejects thinkingBudget even by itself. A numeric budget
// cannot be preserved exactly on Gemini 4, so map its *intent* onto the
// existing Gemini effort ladder; never put the unsupported number on the wire.
// XHIGH is only legal for Gemini 4 Hydrogen; Carbon/Argon cap at HIGH.
func modernGeminiThinkingLevel(effort string, budget *int64, modelName string) string {
	name := strings.ToLower(strings.TrimSpace(modelName))
	if index := strings.LastIndexByte(name, '/'); index >= 0 {
		name = name[index+1:]
	}
	// Image variants have different capabilities from text models. Preserve
	// Gemini 3 Pro Image's implicit thinking instead of injecting a bad enum.
	if strings.HasPrefix(name, "gemini-3-pro-image") {
		return ""
	}
	key := model.CanonicalEffort(effort)
	if key == "" && budget != nil {
		if *budget < 0 {
			return "" // -1 is dynamic/default in 2.5, not LOW in 3/4.
		}
		switch {
		case *budget == 0:
			key = "none"
		case *budget <= int64(geminiBudgetLow):
			key = "low"
		case *budget <= int64(geminiBudgetMedium):
			key = "medium"
		case *budget > int64(geminiBudgetHigh):
			key = "xhigh"
		default:
			key = "high"
		}
	}
	image31 := strings.HasPrefix(name, "gemini-3.1-flash-image") ||
		strings.HasPrefix(name, "gemini-3.1-flash-lite-image")
	switch key {
	case "low", "medium", "high":
		if model.IsNanoBanana3(modelName) && key == "low" {
			return "MINIMAL"
		}
		if image31 {
			if key == "low" {
				return "MINIMAL"
			}
			return "HIGH"
		}
		// Gemini 3 Pro (not 3.1 Pro) offers only LOW/HIGH.
		if strings.HasPrefix(name, "gemini-3-pro") && key == "medium" {
			return "HIGH"
		}
		return strings.ToUpper(key)
	case "xhigh", "max":
		if geminiFourFamily(modelName) == "hydrogen" {
			return "XHIGH"
		}
		return "HIGH"
	case "minimal", "none":
		// Gemini 4, 3.7/3.8 Flash and 3.x Pro reject MINIMAL.
		if geminiFourFamily(modelName) != "" ||
			strings.HasPrefix(name, "gemini-3.7") ||
			strings.HasPrefix(name, "gemini-3.8") ||
			strings.HasPrefix(name, "gemini-3-pro") ||
			strings.HasPrefix(name, "gemini-3.1-pro") {
			return "LOW"
		}
		return "MINIMAL"
	}
	return ""
}

func audioTypeToMimeType(format string) string {
	switch format {
	case "wav":
		return "audio/wav"
	case "mp3":
		return "audio/mp3"
	case "aiff":
		return "audio/aiff"
	case "aac":
		return "audio/aac"
	case "ogg":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	default:
		return "audio/wav"
	}
}

// mimeFromURL infers a MIME type from a remote URL's file extension. Gemini
// fileData parts want an explicit mimeType, and some upstreams reject a bare
// fileUri with an empty mimeType. We only return a value for extensions we are
// confident about; unknown extensions yield "" so callers can leave the field
// empty rather than guessing.
//
// The branch table now lives in the shared, network-free mime helper so Gemini
// and Anthropic infer consistently; this thin wrapper preserves the historic
// call site and behavior (unknown -> "").
func mimeFromURL(rawURL string) string {
	return mime.FromURL(rawURL)
}

// ProjectGeminiEffort selects the native control for a creative request using
// the same budget ceilings and level clamps as the outbound transformer.
func ProjectGeminiEffort(name, effort string) (map[string]any, string) {
	name = strings.ToLower(strings.TrimSpace(name))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	if geminiThreeOrFour(name) {
		level := modernGeminiThinkingLevel(effort, nil, name)
		if level != "" {
			return map[string]any{"thinkingLevel": level, "includeThoughts": true}, strings.ToLower(level)
		}
	} else if strings.HasPrefix(name, "gemini-2.5-") {
		if effort == "none" {
			if strings.HasPrefix(name, "gemini-2.5-flash") {
				return map[string]any{"thinkingBudget": 0, "includeThoughts": false}, "off"
			}
		} else if budget, ok := reasoningToThinkingBudget(effort, name); ok {
			return map[string]any{"thinkingBudget": budget, "includeThoughts": true}, fmt.Sprintf("budget:%d", budget)
		}
	}
	return nil, "unsupported"
}
