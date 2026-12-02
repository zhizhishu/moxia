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

// replyBillableMeta 记录"分子数了哪些部分"，供置信度与证据面板使用。
type replyBillableMeta struct {
	hasReasoning    bool
	reasoningChars  int
	toolArgsCounted bool
	choiceCount     int
	countedParts    []string
}

// replyBillableText 汇总一次回复里"模型逐字吐出、我们看得见"的全部文本，
// 跨所有 choice 求和（n>1 时 output_tokens 也是全部 choice 之和，只数第一个
// 会让比值必然偏低）。返回文本与元信息。
//
// 数的部分：正文 content、tool_calls[].function.arguments、function_call.arguments、
// 可见的 reasoning_content / reasoning / Anthropic thinking 文本、tool_use.input
// 的叶子字符串。不数的部分：JSON 包装与键名。
// 推理文本额外记一份字符数（meta.reasoningChars）：只有分母口径已知时才用它把推理
// 文字从分子里剔掉——能扣推理 token 时两边一起扣；已知并列口径（Gemini）时分母本来
// 不含思考，只剔分子的思考字符。其它情形原行为不变。
func replyBillableText(body string) (string, replyBillableMeta) {
	var meta replyBillableMeta
	if strings.TrimSpace(body) == "" {
		return "", meta
	}
	var shape struct {
		Choices []struct {
			Message *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				ToolCalls        []struct {
					Function *struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
				FunctionCall *struct {
					Arguments string `json:"arguments"`
				} `json:"function_call"`
			} `json:"message"`
			Content json.RawMessage `json:"content"`
		} `json:"choices"`
		// Anthropic 形状：顶层 content 是 block 数组。
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return "", meta
	}
	var sb strings.Builder
	seen := map[string]bool{}
	mark := func(part string) {
		if !seen[part] {
			seen[part] = true
			meta.countedParts = append(meta.countedParts, part)
		}
	}
	// Anthropic 顶层 blocks。
	for _, block := range shape.Content {
		switch block.Type {
		case "text":
			if strings.TrimSpace(block.Text) != "" {
				sb.WriteString(block.Text)
				mark("content")
			}
		case "thinking", "redacted_thinking":
			meta.hasReasoning = true
			if strings.TrimSpace(block.Thinking) != "" {
				sb.WriteString(block.Thinking)
				meta.reasoningChars += len([]rune(block.Thinking))
				mark("reasoning")
			}
		case "tool_use", "server_tool_use":
			if s := jsonLeafText(block.Input); s != "" {
				sb.WriteString(s)
				meta.toolArgsCounted = true
				mark("tool_arguments")
			}
		}
	}
	for _, ch := range shape.Choices {
		meta.choiceCount++
		if ch.Message != nil {
			if s := rawJSONText(ch.Message.Content); s != "" {
				sb.WriteString(s)
				mark("content")
			}
			// 两个推理字段各计各的：原文行为就是分别计入分子，现在也只在分母口径
			// 已知时才把两份一起从分子里剔掉（meta.reasoningChars 各自累加）。
			if s := rawJSONString(ch.Message.ReasoningContent); strings.TrimSpace(s) != "" {
				sb.WriteString(s)
				meta.hasReasoning = true
				meta.reasoningChars += len([]rune(s))
				mark("reasoning")
			}
			if s := rawJSONString(ch.Message.Reasoning); strings.TrimSpace(s) != "" {
				sb.WriteString(s)
				meta.hasReasoning = true
				meta.reasoningChars += len([]rune(s))
				mark("reasoning")
			}
			for _, tc := range ch.Message.ToolCalls {
				if tc.Function != nil && strings.TrimSpace(tc.Function.Arguments) != "" {
					sb.WriteString(tc.Function.Arguments)
					meta.toolArgsCounted = true
					mark("tool_arguments")
				}
			}
			if ch.Message.FunctionCall != nil && strings.TrimSpace(ch.Message.FunctionCall.Arguments) != "" {
				sb.WriteString(ch.Message.FunctionCall.Arguments)
				meta.toolArgsCounted = true
				mark("tool_arguments")
			}
		}
		if s := rawJSONText(ch.Content); s != "" {
			sb.WriteString(s)
			mark("content")
		}
	}
	return sb.String(), meta
}
