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

// visibleReplyText 从响应 JSON 里取出助手可见的正文。
//
// 取不出来就返回空字符串，让调用方跳过——**不拿整个 JSON 顶替**，
// 否则字段名和转义会被算成"正文"，比值立刻失真。
func visibleReplyText(body string) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	var shape struct {
		Choices []struct {
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			// Anthropic / 原生协议的顶层 content 也兼容一下。
			Content json.RawMessage `json:"content"`
		} `json:"choices"`
		// Anthropic 形状。
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return ""
	}
	if len(shape.Content) > 0 {
		var sb strings.Builder
		for _, c := range shape.Content {
			if c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		if sb.Len() > 0 {
			return sb.String()
		}
	}
	for _, ch := range shape.Choices {
		if ch.Message != nil {
			if s := rawJSONText(ch.Message.Content); s != "" {
				return s
			}
		}
		if s := rawJSONText(ch.Content); s != "" {
			return s
		}
	}
	return ""
}

// hasAnyVisibleOutput 报告这次回复是否存在**任何**产出。
//
// 🔴 不能用「正文是不是空的」来判空。一轮正常的回复可以是：
//   - 纯工具调用：正文空，全部内容在 tool_calls / tool_use 里；
//   - 纯推理：正文空，内容在 reasoning_content / thinking block 里；
//   - 结构化输出：正文空，内容在 function_call / json 里。
//
// 这三种都花了 output token 而且有真实产出。只看正文会把它们一律判成
// "回复正文是空的，却记了 N 个输出 token" —— 一个会让用户去查上游、
// 实际什么都没错的假警报。
func hasAnyVisibleOutput(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	if strings.TrimSpace(visibleReplyText(body)) != "" {
		return true
	}
	// 日志落库时媒体数据被换成了占位符（metrics.go 的 filterResponseForLog）：
	// 图片 URL 与音频 data 都变成 "[...data omitted for storage]"。占位符在 =
	// 当时**确实有**媒体产出，output token 计得有理——不能报"空回复计了费"。
	if strings.Contains(body, "omitted for storage") {
		return true
	}
	// 图片另存后，响应里的图是 "[image: image/png, 245KB, id=<sha256>]"（见
	// relay/log_image_capture.go），同样说明当时确实有图片产出。
	if strings.Contains(body, `"[image: `) && strings.Contains(body, ", id=") {
		return true
	}
	// http(s) 图片链接现在原样记在 image_url 里，同样是图片产出。
	if strings.Contains(body, `"image_url":{"url":"http`) {
		return true
	}

	var shape struct {
		Choices []struct {
			Message *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				// OpenRouter/Ollama 风格的第二个推理字段，只认 reasoning_content
				// 会把纯推理回复误报成空回复。
				Reasoning    json.RawMessage `json:"reasoning"`
				Refusal      string          `json:"refusal"`
				ToolCalls    json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage `json:"function_call"`
			} `json:"message"`
			Delta *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
			// 有些网关把工具调用挂在 choice 级别。
			ToolCalls json.RawMessage `json:"tool_calls"`
		} `json:"choices"`
		// Anthropic 原生形状：content 是 block 数组。
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		// 少数协议把工具调用放在顶层。
		ToolCalls json.RawMessage `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		// 解析不了就**不放行也不报警**：判"空"需要证据，解析失败不是证据。
		// 这里返回 true 表示"无法证明它是空的"，宁可漏报也不误报。
		return true
	}

	if rawJSONPresent(shape.ToolCalls) {
		return true
	}
	for _, block := range shape.Content {
		switch block.Type {
		case "thinking", "redacted_thinking", "tool_use", "server_tool_use":
			return true
		}
		if strings.TrimSpace(block.Thinking) != "" || rawJSONPresent(block.Input) {
			return true
		}
	}
	for _, ch := range shape.Choices {
		if rawJSONPresent(ch.ToolCalls) {
			return true
		}
		if ch.Message != nil {
			if rawJSONPresent(ch.Message.ToolCalls) || rawJSONPresent(ch.Message.FunctionCall) ||
				strings.TrimSpace(rawJSONString(ch.Message.ReasoningContent)) != "" ||
				strings.TrimSpace(rawJSONString(ch.Message.Reasoning)) != "" ||
				strings.TrimSpace(ch.Message.Refusal) != "" {
				return true
			}
		}
		if ch.Delta != nil {
			if rawJSONPresent(ch.Delta.ToolCalls) ||
				strings.TrimSpace(rawJSONString(ch.Delta.ReasoningContent)) != "" ||
				strings.TrimSpace(rawJSONString(ch.Delta.Reasoning)) != "" {
				return true
			}
		}
	}
	return false
}
