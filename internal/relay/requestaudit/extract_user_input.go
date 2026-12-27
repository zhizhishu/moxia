package requestaudit

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// extract_user_input.go — 审查只看「最新一轮用户输入」。
//
// 为什么：编码类客户端（Claude Code / Codex / Gemini CLI）的正文里，前几千字符全是静态
// 系统提示与工具声明，真正的用户要求排在最后。照正文从头取样会出三种假故障：
//   - OpenAI 只看到静态前缀就报 text exceeds 12000 characters；
//   - 历史里的 tool_use / thinking / functionCall 块被当成未知部件，报
//     content part is not supported；
//   - 决策模型指纹命中的是静态前缀，换了新指令照样复用旧结论。
//
// 与 sub2api（backend/internal/service/content_moderation_input.go）的差异：sub2api 只在
// **最后一条**消息是 user 时才取样，agent 工具轮（末尾是 assistant/tool）直接返回空值
// 跳过审查。Moxia 改为回溯到最近一条有真实内容的 user 消息，原因有三：
//  1. Moxia 每个请求按方法各写一行记录；空输入会让 agent 的每一步都落成 fail-open 的
//     unaudited 行 + WARN 日志；
//  2. 末尾伪造一条 assistant/tool 轮就能绕过审查；
//  3. 决策指纹取「最新真实用户文本」，同一条用户指令下的多步 agent 请求本就该共用一条
//     缓存结论。
// 工具输出（tool_result / function_call_output / functionResponse）OpenAI 与决策模型都
// 不审，一律丢弃——不能当成「用户说了这句话」。

// decodeJSONObject 严格解出一个 JSON 对象：必须是单个对象，对象之后不得再有内容。
// 与 extractModerationInput 同一口径（json.Decoder + UseNumber + 尾随内容检查）。
func decodeJSONObject(body []byte) (map[string]any, bool) {
	var root map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil || root == nil {
		return nil, false
	}
	if len(bytes.TrimSpace(body[decoder.InputOffset():])) != 0 {
		return nil, false
	}
	return root, true
}

// latestUserContent 取「最新一轮用户输入」并按审查口径清洗。返回 false 表示这不是能
// 识别的 chat 形状：调用方退回既有行为（OpenAI 走全量 walker，决策模型取正文前 24KB）。
//
// 形状判定按顺序命中即止（顶层 system/tools/instructions 一律不进聊天形状的审查范围——
// 那正是把静态前缀当用户输入的那个 bug）：
//  1. messages（OpenAI Chat / Anthropic Messages）；
//  2. input（OpenAI Responses）；
//  3. contents（Gemini）；
//  4. 其余（纯 prompt 的图片/视频、自定义载荷）不认。
func latestUserContent(root map[string]any) (any, bool) {
	if messages, ok := root["messages"].([]any); ok {
		return latestChatUserContent(messages)
	}
	if raw, ok := root["input"]; ok && raw != nil {
		return latestResponsesUserContent(raw)
	}
	if contents, ok := root["contents"].([]any); ok {
		return latestGeminiUserContent(contents)
	}
	return nil, false
}

// latestChatUserContent 从 messages 末尾往回找最近一条有真实内容的 user 消息：
// assistant/developer/tool/function/system/model 以及 role 缺失的条目一律跳过。
func latestChatUserContent(messages []any) (any, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		message, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if strings.ToLower(strings.TrimSpace(stringField(message["role"]))) != "user" {
			continue
		}
		content := cleanUserContent(message["content"])
		if hasRealModerationContent(content) {
			return content, true
		}
	}
	return nil, false
}

// latestResponsesUserContent 处理 Responses 的 input：字符串、单个条目，或条目数组。
// 数组里只要有一个非对象元素（例如 embeddings 的 ["a","b"]）就整体放弃——那是输入值
// 数组而不是对话轮次，交给全量 walker。
func latestResponsesUserContent(raw any) (any, bool) {
	switch v := raw.(type) {
	case string:
		content := cleanUserContent(v)
		return content, content != nil
	case map[string]any:
		content := responsesItemContent(v)
		return content, content != nil
	case []any:
		items := make([]map[string]any, 0, len(v))
		for _, item := range v {
			entry, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			items = append(items, entry)
		}
		for i := len(items) - 1; i >= 0; i-- {
			if content := responsesItemContent(items[i]); content != nil {
				return content, true
			}
		}
	}
	return nil, false
}

// responsesItemContent 取一个 Responses 条目里的用户内容。不是用户条目、或清洗后没有
// 真实内容都返回 nil：function_call/function_call_output/reasoning/item_reference 这些
// 历史轮次不是用户说的话。
func responsesItemContent(item map[string]any) any {
	role := strings.ToLower(strings.TrimSpace(stringField(item["role"])))
	if role != "" && role != "user" {
		return nil
	}
	kind := strings.ToLower(strings.TrimSpace(stringField(item["type"])))
	var content any
	switch {
	case role == "" && (kind == "input_text" || kind == "input_image"):
		// 无角色的 input_text/input_image 自己就是一个部件。
		content = cleanUserContent(item)
	case role == "" && kind != "message":
		return nil
	default:
		content = cleanUserContent(item["content"])
	}
	if !hasRealModerationContent(content) {
		return nil
	}
	return content
}

// latestGeminiUserContent 从 Gemini 的 contents 末尾往回找最近的 user 轮次；model 轮次
// （functionCall/代码执行）跳过。
func latestGeminiUserContent(contents []any) (any, bool) {
	for i := len(contents) - 1; i >= 0; i-- {
		entry, ok := contents[i].(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(stringField(entry["role"])))
		if role != "" && role != "user" {
			continue
		}
		content := cleanGeminiParts(entry["parts"])
		if hasRealModerationContent(content) {
			return content, true
		}
	}
	return nil, false
}

// geminiOmittedPartKeys 是 Gemini 的「非用户发言」部件：函数调用/函数响应/代码执行。
var geminiOmittedPartKeys = []string{
	"functionCall", "functionResponse", "function_call", "function_response", "executableCode", "codeExecutionResult",
}

// cleanGeminiParts 清洗 Gemini 的一轮 parts：函数调用/函数响应/代码执行/thought 部件不是
// 用户说的话，直接丢弃；其余部件按 cleanUserContent 处理。
func cleanGeminiParts(value any) any {
	parts, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0, len(parts))
	for _, part := range parts {
		if entry, ok := part.(map[string]any); ok && geminiPartOmitted(entry) {
			continue
		}
		if cleaned := cleanUserContent(part); cleaned != nil {
			out = append(out, cleaned)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func geminiPartOmitted(part map[string]any) bool {
	if thought, ok := part["thought"].(bool); ok && thought {
		return true
	}
	for _, key := range geminiOmittedPartKeys {
		if _, ok := part[key]; ok {
			return true
		}
	}
	return false
}

// ignoredUserContentPart 判断这个内容部件类型是不是历史工具轮/推理过程的产物：它们
// 不是用户这句话的内容，OpenAI 审查与决策模型都不审。丢弃时静默（不打 content part is
// not supported），否则每一段历史工具调用都会变成一条虚假的「未送审」。
func ignoredUserContentPart(kind string) bool {
	switch kind {
	case "tool_use", "tool_result", "function_call", "function_call_output",
		"custom_tool_call", "custom_tool_call_output", "thinking", "redacted_thinking",
		"reasoning", "server_tool_use", "web_search_tool_result", "mcp_tool_use",
		"mcp_tool_result", "mcp_call", "computer_call", "computer_call_output",
		"local_shell_call", "local_shell_call_output", "item_reference":
		return true
	}
	return false
}

// cleanUserContent 清洗「一轮用户输入」：剥掉 harness 注入的 <system-reminder> 上下文、
// 丢掉历史工具轮与推理部件，其余部件原样保留——这样 moderationCollector.content() 仍会
// 给出图片 data URL 与诚实的「这一类没法送审」标记（远端图片不抓取、文件/音频/视频不
// 支持、真未知部件报 content part is not supported，但只限最新一轮）。
func cleanUserContent(value any) any {
	switch v := value.(type) {
	case string:
		text := stripSystemReminders(v)
		if text == "" {
			return nil
		}
		return text
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if cleaned := cleanUserContent(item); cleaned != nil {
				out = append(out, cleaned)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case map[string]any:
		kind := strings.ToLower(strings.TrimSpace(stringField(v["type"])))
		if ignoredUserContentPart(kind) {
			return nil
		}
		text, isText := v["text"].(string)
		if !isText || (kind != "" && kind != "text" && kind != "input_text") {
			return v
		}
		stripped := stripSystemReminders(text)
		if stripped == "" && !hasOtherContentKeys(v) {
			return nil
		}
		copied := make(map[string]any, len(v))
		for key, item := range v {
			copied[key] = item
		}
		copied["text"] = stripped
		return copied
	}
	return value
}

// hasOtherContentKeys 判断文本部件除 type/text 之外还有没有承载内容的字段：有就不能整块
// 丢掉（同一个 map 里可能还挂着媒体引用）。
func hasOtherContentKeys(part map[string]any) bool {
	for key, value := range part {
		if key == "type" || key == "text" || value == nil {
			continue
		}
		return true
	}
	return false
}

const (
	systemReminderOpenTag  = "<system-reminder>"
	systemReminderCloseTag = "</system-reminder>"
)

// stripSystemReminders 去掉 harness 注入的 <system-reminder>…</system-reminder> 上下文，
// 同一段文本里真正的用户输入前后都保留：sub2api 见到开头有 reminder 就整段丢掉，Moxia
// 只丢 reminder 本身。**未闭合**的开标签一律不动剩余文本——宁可多送审，也不能让一个
// 不闭合的标签把用户正文藏掉（那就是一条绕过审查的路）。
func stripSystemReminders(text string) string {
	for {
		start := strings.Index(text, systemReminderOpenTag)
		if start < 0 {
			break
		}
		rest := text[start+len(systemReminderOpenTag):]
		end := strings.Index(rest, systemReminderCloseTag)
		if end < 0 {
			break
		}
		text = text[:start] + rest[end+len(systemReminderCloseTag):]
	}
	return strings.TrimSpace(text)
}

// hasRealModerationContent 判断清洗后的内容是否真的有东西可审：文本非空、有能送审的
// 图片，或确有「这一类没法送审」的实情（远端图片/文件/音频等标记）。空文本部件与被整段
// 剥掉的 reminder 都不算。
func hasRealModerationContent(value any) bool {
	if value == nil {
		return false
	}
	probe := probeModerationContent(value)
	return strings.TrimSpace(probe.Text) != "" || len(probe.Images) > 0 || len(probe.Uncovered) > 0
}

// probeModerationContent 用真的 collector 跑一遍：拿到的就是实际要送审的形状。
func probeModerationContent(value any) ModerationInput {
	var c moderationCollector
	c.content(value)
	c.Text = c.text.String()
	return c.ModerationInput
}

// decisionSample 给决策模型取样本：识别得出的 chat 形状只送「最新一轮用户输入」的文本，
// 其余正文（图片生成 prompt、embeddings、自定义载荷、非 JSON、超限片段）仍按工单取正文
// 前 24KB。返回的字节永远不超过 MaxSampleBytes，且不会切开一个 UTF-8 符号。
func decisionSample(input RequestInput) []byte {
	if input.Uncovered != "" || input.SampleOnly || input.MultipartBoundary != "" {
		return Sample(input.Body)
	}
	root, ok := decodeJSONObject(input.Body)
	if !ok {
		return Sample(input.Body)
	}
	content, ok := latestUserContent(root)
	if !ok {
		return Sample(input.Body)
	}
	text := probeModerationContent(content).Text
	if strings.TrimSpace(text) == "" {
		// 最新一轮只有图片/只有没法送审的部件：没有可问的文本，退回原文取样。
		return Sample(input.Body)
	}
	return truncateSampleUTF8(text, MaxSampleBytes)
}

// truncateSampleUTF8 取 text 的前 maxBytes 字节，只去掉被预算切开的那个 UTF-8 符号。
func truncateSampleUTF8(text string, maxBytes int) []byte {
	raw := []byte(text)
	if len(raw) <= maxBytes {
		return raw
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return raw[:cut]
}

// stringField 取一个 JSON 字符串字段；非字符串一律当空。
func stringField(value any) string {
	text, _ := value.(string)
	return text
}

// userTextUnits 与最新轮提取共用协议清洗规则，不能把无文本的对话回退成含系统提示的 JSON。
func userTextUnits(body []byte) ([]string, bool) {
	return decisionUserTextUnits(body, false)
}

func decisionUserTextUnits(body []byte, requireCurrentText bool) ([]string, bool) {
	root, ok := decodeJSONObject(body)
	if !ok {
		return nil, false
	}
	return decisionUnitsFromObject(root, requireCurrentText)
}

func decisionUnitsFromObject(root map[string]any, requireCurrentText bool) ([]string, bool) {
	var units []string
	latestNonText := false
	finish := func() ([]string, bool) {
		if requireCurrentText && latestNonText {
			// A prior user's text is not a review of a new media-only turn.
			return nil, true
		}
		return units, true
	}
	appendText := func(content any) {
		if content == nil {
			return
		}
		probe := probeModerationContent(content)
		if strings.TrimSpace(probe.Text) != "" {
			units = append(units, probe.Text)
			latestNonText = false
		} else if len(probe.Images) > 0 || len(probe.Uncovered) > 0 {
			latestNonText = true
		}
	}
	if messages, ok := root["messages"].([]any); ok {
		for _, message := range messages {
			m, _ := message.(map[string]any)
			if strings.EqualFold(strings.TrimSpace(stringField(m["role"])), "user") {
				appendText(cleanUserContent(m["content"]))
			}
		}
		return finish()
	}
	if raw := root["input"]; raw != nil {
		switch v := raw.(type) {
		case string:
			appendText(cleanUserContent(v))
		case map[string]any:
			appendText(responsesItemContent(v))
		case []any:
			recognized := false
			for _, item := range v {
				if m, ok := item.(map[string]any); ok {
					recognized = true
					if !ignoredUserContentPart(stringField(m["type"])) {
						appendText(responsesItemContent(m))
					}
				}
			}
			if !recognized {
				return nil, false
			}
		default:
			return nil, false
		}
		return finish()
	}
	if contents, ok := root["contents"].([]any); ok {
		for _, item := range contents {
			entry, _ := item.(map[string]any)
			role := strings.ToLower(strings.TrimSpace(stringField(entry["role"])))
			if role == "" || role == "user" {
				appendText(cleanGeminiParts(entry["parts"]))
			}
		}
		return finish()
	}
	return nil, false
}
