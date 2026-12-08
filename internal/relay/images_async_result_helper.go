package relay

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// 异步生图结果的严格准入（D-IMG-P1-2）。
//
// 旧实现把 data[i].b64_json 换成一句 "(omitted: N bytes of base64 image data)" 占位符
// 再落库，执行器只要看到 result_json 非空就判 completed。于是"上游只回 b64"的任务对
// 客户端是**成功**，但那张图一个字节都没有：用户付了钱拿不到东西，而日志里还写着
// completed。这里把三件事一次收紧：
//
//  1. **准入**：2xx 里的错误对象、空 data、任何一项既没有可用 http/https URL 又没有
//     「真的是 base64 且非空」的 b64_json，一律判"不可交付"。执行器据此走
//     failed + 退款，绝不记一个空的 completed。
//  2. **保真**：可交付的结果原样落库，**绝不**用占位符替换 b64 —— 占位符本身就是
//     "completed 但没有图"的另一种写法。
//  3. **容量**：result_json 落在 imageTaskResultLimit 以内才写；超了就是"存不下也交不
//     出去"，同样走 failed + 退款，并给出可读的原因（写进 error_message）。
//
// 为什么用 result_json 存 b64，而不是另造一个文件仓 + 下载端点：交付面只有
// GET /v1/images/tasks/{id} 这一条（查询侧已有 op.ImageTaskGetForOwner 的调用者+用户
// 双重归属过滤），没有第二个对外的图床端点；写库是唯一既能保真、又不新增对外鉴权面的
// 做法。容量上限同时被列类型卡住（MySQL TEXT 65535 字节，见 imageTaskResultLimit）。

// ImageTaskResultPayloadChecked 判定一条 2xx 上游响应能否交付，并给出落库形状。
//
// 返回：
//   - resultJSON：要写进 image_tasks.result_json 的合法 JSON（不可交付时为空串）；
//   - imageURL：结果里第一张图的 http/https 地址（只有 b64 时为空串）；
//   - rejectReason：不可交付的可读原因（可直接写进 error_message；可交付时为空串）。
//
// 不可交付的三种形状都**不**返回原始字节：上游 2xx 的错误体可能有内网信息/HTML 错误页，
// 落库只会让运维误以为那是结果。
func ImageTaskResultPayloadChecked(body []byte) (resultJSON, imageURL, rejectReason string) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", "", "upstream returned a body that is not a JSON image result"
	}
	if reason := imageTaskResultErrorObjectReason(raw); reason != "" {
		return "", "", reason
	}
	items, ok := raw["data"].([]any)
	if !ok || len(items) == 0 {
		// 空 data / data 不是数组 / 根本没有 data：没有图可交付。
		// 顶层单独一个 url 也不放行——契约要求的形状是 data[]，放宽等于给
		// "上游把错误塞进 url 字段"留后门。
		return "", "", "upstream returned no image data (data is missing, not an array, or empty)"
	}
	for index, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return "", "", fmt.Sprintf("upstream image item %d is not an object", index+1)
		}
		b64 := strings.TrimSpace(imageTaskStringValue(entry["b64_json"]))
		itemURL := strings.TrimSpace(imageTaskStringValue(entry["url"]))
		urlOK := imageTaskValidHTTPURL(itemURL)
		switch {
		case b64 != "" && len(b64) > imageTaskResultLimit:
			// 单张图就超过整个 result 列的预算：除非同一项还带可用 URL，否则这一单
			// 存不下也交不出去（这里先按长度判，避免为了验证去解码 8MB base64）。
			if !urlOK {
				return "", "", fmt.Sprintf("upstream image item %d carries %d bytes of base64 image data, more than the %d byte result storage limit",
					index+1, len(b64), imageTaskResultLimit)
			}
		case b64 != "" && !imageTaskValidBase64Image(b64) && !urlOK:
			return "", "", fmt.Sprintf("upstream image item %d has a b64_json that is not valid non-empty base64", index+1)
		case b64 == "" && !urlOK:
			return "", "", fmt.Sprintf("upstream image item %d has neither a non-empty b64_json nor an http(s) URL", index+1)
		}
	}
	marshaled, err := json.Marshal(raw)
	if err != nil {
		return "", "", "upstream image result could not be re-encoded for the task store"
	}
	if len(marshaled) > imageTaskResultLimit {
		return "", "", fmt.Sprintf("upstream image result is %d bytes, more than the %d byte result storage limit", len(marshaled), imageTaskResultLimit)
	}
	return string(marshaled), imageTaskURLFromPayload(raw), ""
}

// ImageTaskResultLogPayload 把可交付的 result_json 变成"只给日志看"的副本：b64 换成
// 字节数提示。
//
// 钱与交付都靠 result_json 保真，日志只是给人看的形状：relay_logs 的正文列自带预算，
// 把几 MB base64 翻进去既撑行也没人读。历史日志口径（与同步图片一致）一直是"结果形状
// 可见、图字节不进日志"，这里只保住这一条，不动落库内容。
func ImageTaskResultLogPayload(resultJSON string) string {
	trimmed := strings.TrimSpace(resultJSON)
	if trimmed == "" {
		return ""
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return trimmed
	}
	items, ok := raw["data"].([]any)
	if !ok {
		return trimmed
	}
	changed := false
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		b64, ok := entry["b64_json"].(string)
		if !ok || strings.TrimSpace(b64) == "" {
			continue
		}
		entry["b64_json"] = fmt.Sprintf("(omitted from the log: %d bytes of base64 image data)", len(b64))
		changed = true
	}
	if !changed {
		return trimmed
	}
	marshaled, err := json.Marshal(raw)
	if err != nil {
		return trimmed
	}
	return string(marshaled)
}

// imageTaskImageURL 从落库的 result_json 里取出结果图片地址（没有就空串）。
//
// 取不到不算错：有的上游只回 b64_json，那种情况下 result 里仍有可交付的图字节，
// 只是没有可直接访问的 URL。客户端拿 result 自己处理。
func imageTaskImageURL(resultJSON string) string {
	if strings.TrimSpace(resultJSON) == "" {
		return ""
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(resultJSON), &raw); err != nil {
		return ""
	}
	return imageTaskURLFromPayload(raw)
}

// imageTaskURLFromPayload 在常见的两种形状里找图片地址：顶层 url，或 data[i].url
// （OpenAI images 的标准形状）。**两个出口都过同一道 http(s) 校验**：
//
// 不校验的后果是真实的：上游把 javascript:alert(1) / data: / 相对路径放在顶层 url，
// 而 data[i] 里另有一张正常图时，image_url 会回一个客户端点开就执行脚本的地址。
func imageTaskURLFromPayload(raw map[string]any) string {
	if u := strings.TrimSpace(imageTaskStringValue(raw["url"])); imageTaskValidHTTPURL(u) {
		return u
	}
	items, ok := raw["data"].([]any)
	if !ok || len(items) == 0 {
		return ""
	}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if u := strings.TrimSpace(imageTaskStringValue(entry["url"])); imageTaskValidHTTPURL(u) {
			return u
		}
	}
	return ""
}

// imageTaskResultErrorObjectReason 认出"HTTP 2xx 但正文是错误对象"的形状。
//
// 用户口径（2026-12）：**只要带了非 null 的 error 字段就算错误包**，包括 {} 与 [] ——
// 空对象也是上游在说"出错了，细节没给"，不能因为它是空的就当作有结果；
// 只有 error: null（字段存在但明确的空值）才兼容放行。这类回包是最危险的假成功：
// 状态码 200、正文却写着出错，旧逻辑（JSON 能解析 = 有结果）会把它记成 completed。
func imageTaskResultErrorObjectReason(raw map[string]any) string {
	const reason = "upstream returned an error object with an HTTP 2xx status"
	if value, ok := raw["error"]; ok && value != nil {
		return reason
	}
	if strings.EqualFold(strings.TrimSpace(imageTaskStringValue(raw["object"])), "error") {
		return reason
	}
	if strings.EqualFold(strings.TrimSpace(imageTaskStringValue(raw["type"])), "error") {
		return reason
	}
	switch strings.ToLower(strings.TrimSpace(imageTaskStringValue(raw["status"]))) {
	case "failed", "failure", "error":
		return reason
	}
	return ""
}

// imageTaskStringValue 只取字符串字段；类型不对一律当空串（不 panic、不猜）。
func imageTaskStringValue(value any) string {
	s, _ := value.(string)
	return s
}

// imageTaskValidHTTPURL 只认绝对 http/https 且带主机的地址。
//
// 刻意比 url.Parse 严格：data: URI（本身就是另一份 b64）、相对路径、file:、空主机
// 都不算"可交付的图片地址"——下游客户端点开它们只会得到一句错误。
func imageTaskValidHTTPURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return false
	}
	return strings.TrimSpace(parsed.Host) != ""
}

// imageTaskValidBase64Image 报告 b64_json 是否是"真的是 base64 且解码后非空"。
//
// 为什么必须解码而不是只看长度：占位符 "(omitted: N bytes ...)"、"!!!"、截断的 base64
// 长度都很正常，只有解码才分得出来。四种编码都接受（标准/URL 安全，带或不带填充），
// 因为不同上游的实现不统一；但**解码后必须是零字节以上**，空图不算图。
func imageTaskValidBase64Image(raw string) bool {
	compact := imageTaskCompactBase64(raw)
	if compact == "" {
		return false
	}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		decoded, err := encoding.DecodeString(compact)
		if err == nil {
			return len(decoded) > 0
		}
	}
	return false
}

// imageTaskCompactBase64 去掉 base64 里的空白（有的上游按 76 列折行）。
//
// 只在真的含空白时才复制一份，避免给常见的单行 base64 多分配一次等长内存。
func imageTaskCompactBase64(raw string) string {
	if !strings.ContainsAny(raw, " \t\r\n") {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
