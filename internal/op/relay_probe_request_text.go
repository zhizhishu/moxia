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

// requestBillableMeta 记录请求侧复算数了哪些部分、遇到了哪些不可计算量。
type requestBillableMeta struct {
	hasMedia         bool
	hasTools         bool
	toolArgsCounted  bool
	reasoningCounted bool
	countedParts     []string
}

// requestBillableText 收集请求里"模型逐字读到"的全部文本：所有 message 的正文、
// system、prompt、assistant 历史里的 tool_calls 参数、重放的 reasoning、
// Anthropic 的 tool_use/tool_result/thinking 块、顶层 tools 的名称/描述/schema
// 叶子字符串。不数 JSON 包装与键名（包装开销有界，远在容差之内）。
//
// 媒体部件（图片/音频/文件）不数也无法数——日志只存了占位符，token 量不可恢复，
// 通过 meta.hasMedia 告知调用方整条跳过。
func requestBillableText(body string) (string, requestBillableMeta) {
	var meta requestBillableMeta
	if strings.TrimSpace(body) == "" {
		return "", meta
	}
	var shape struct {
		Messages []struct {
			Role             string          `json:"role"`
			Content          json.RawMessage `json:"content"`
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"`
			Images           json.RawMessage `json:"images"`
			Audio            json.RawMessage `json:"audio"`
			ToolCalls        []struct {
				Function *struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
			FunctionCall *struct {
				Arguments string `json:"arguments"`
			} `json:"function_call"`
		} `json:"messages"`
		System json.RawMessage `json:"system"`
		Prompt json.RawMessage `json:"prompt"`
		Tools  json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return "", meta
	}
	var sb strings.Builder
	contentCounted := false
	systemCounted := false
	promptCounted := false
	if s := rawJSONText(shape.System); s != "" {
		sb.WriteString(s)
		systemCounted = true
	}
	for _, msg := range shape.Messages {
		if messageContentBillableText(msg.Content, &meta, &sb) {
			contentCounted = true
		}
		if rawJSONPresent(msg.Images) || rawJSONPresent(msg.Audio) {
			meta.hasMedia = true
		}
		if s := rawJSONString(msg.ReasoningContent); strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			meta.reasoningCounted = true
		}
		if s := rawJSONString(msg.Reasoning); strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			meta.reasoningCounted = true
		}
		for _, tc := range msg.ToolCalls {
			if tc.Function != nil && strings.TrimSpace(tc.Function.Arguments) != "" {
				sb.WriteString(tc.Function.Arguments)
				meta.toolArgsCounted = true
			}
		}
		if msg.FunctionCall != nil && strings.TrimSpace(msg.FunctionCall.Arguments) != "" {
			sb.WriteString(msg.FunctionCall.Arguments)
			meta.toolArgsCounted = true
		}
	}
	if sb.Len() == 0 {
		if s := rawJSONText(shape.Prompt); s != "" {
			sb.WriteString(s)
			promptCounted = true
		}
	}
	if s := jsonLeafText(shape.Tools); s != "" {
		sb.WriteString(s)
		meta.hasTools = true
	}
	// counted_parts 按真实数到的内容标注：content 块里的 tool_use / thinking
	// 也归到各自的类目，不再笼统写成"正文"。
	if systemCounted {
		meta.countedParts = append(meta.countedParts, "system")
	}
	if contentCounted || promptCounted {
		meta.countedParts = append(meta.countedParts, "content")
	}
	if meta.reasoningCounted {
		meta.countedParts = append(meta.countedParts, "reasoning")
	}
	if meta.toolArgsCounted {
		meta.countedParts = append(meta.countedParts, "tool_arguments")
	}
	if meta.hasTools {
		meta.countedParts = append(meta.countedParts, "tools_schema")
	}
	return sb.String(), meta
}

// messageContentBillableText 把一条 message 的 content 数进 sb：纯字符串、
// 文本部件、Anthropic 的 tool_use.input / tool_result / thinking 块。
// 遇到媒体部件置 meta.hasMedia。返回是否数到了内容。
func messageContentBillableText(raw json.RawMessage, meta *requestBillableMeta, sb *strings.Builder) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			return true
		}
		return false
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		Input    json.RawMessage `json:"input"`
		Content  json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return false
	}
	counted := false
	for _, p := range parts {
		switch p.Type {
		case "text", "":
			if strings.TrimSpace(p.Text) != "" {
				sb.WriteString(p.Text)
				counted = true
			}
		case "thinking", "redacted_thinking":
			if strings.TrimSpace(p.Thinking) != "" {
				sb.WriteString(p.Thinking)
				meta.reasoningCounted = true
				counted = true
			}
		case "tool_use", "server_tool_use":
			if s := jsonLeafText(p.Input); s != "" {
				sb.WriteString(s)
				meta.toolArgsCounted = true
				counted = true
			}
		case "tool_result":
			// tool_result 的 content 还是一段部件数组，递归数它的文本。
			if messageContentBillableText(p.Content, meta, sb) {
				counted = true
			}
		case "image_url", "image", "input_audio", "audio", "input_image", "file", "video":
			meta.hasMedia = true
		}
	}
	return counted
}
