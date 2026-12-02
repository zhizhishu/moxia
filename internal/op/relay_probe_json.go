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

// jsonLeafText 递归收集一段 JSON 里全部字符串**值**（键名与包装不数——
// 那才是"模型逐字读到的文本"，键名是结构开销）。用于 tool_use.input 与
// 顶层 tools 的 schema 描述。
func jsonLeafText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	var sb strings.Builder
	collectJSONLeafStrings(v, &sb)
	return sb.String()
}

func collectJSONLeafStrings(v any, sb *strings.Builder) {
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) != "" {
			sb.WriteString(t)
		}
	case []any:
		for _, item := range t {
			collectJSONLeafStrings(item, sb)
		}
	case map[string]any:
		for _, val := range t {
			collectJSONLeafStrings(val, sb)
		}
	}
}

// rawJSONPresent 报告一段 RawMessage 是否有实质内容（空和字面 null 都不算）。
func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "[]" && trimmed != `""` && trimmed != "{}"
}

// rawJSONString 把可能是 JSON 字符串的 RawMessage 解回纯文本。
func rawJSONString(raw json.RawMessage) string {
	if !rawJSONPresent(raw) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// rawJSONText 把 content 字段的三种常见形状（字符串 / 部件数组 / 空）取成纯文本。
func rawJSONText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Type == "text" || p.Type == "" {
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return ""
}
