package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
)

type proxySSEOptions struct {
	ScanAllData             bool
	CaptureResponsesID      bool
	StopOnResponsesTerminal bool
	// HoldEventShell 让 event: 这类**协议外壳**扣在本地，等这个事件被 data 行确认后再一起写下游
	// （报告 M2 及其返工 2）：换候选时整组丢弃，不留「半个 opener」。
	//
	// 为什么只对图片链开：图片是会跨候选重试的路径，上游先发 event: 再沉默时，直接
	// flush 的 event: 会留在下游，换家后新候选的 data 就套上了前一个家的事件名（半个
	// opener 串家）。raw / videos 等家族维持逐行 flush 的原有行为，不在这一包里改口径。
	HoldEventShell bool
	// RedactUpstreamErrorEvents 把上游 SSE 里的错误帧与普通数据分开处理：客户端只看到
	// clientSafeUpstreamMessage 打码后的一句安全文案，原始诊断只进内部日志（报告 M2）。
	//
	// 打开后按**完整帧**判定（报告 M2 返工 3）：帧内所有 data: 行按 SSE 规则连起来再判，
	// 所以「无事件名、被拆成多行的 JSON 错误」「顶层 type:error」都认得；判定前整帧扣在
	// 本地，一旦确认是上游错误就只写一帧安全错误并结束这条流（不再继续读到 EOF 记成功）。
	RedactUpstreamErrorEvents bool
	// ClientSafeSecrets 是本次尝试实际用到的敏感原文（渠道 key、base URL 原文与 host），
	// 供 clientSafeUpstreamMessage 做精确替换。
	ClientSafeSecrets []string
	AuditSecrets      []string
	RequestModel      string
	Terms             []string
}

func (o proxySSEOptions) clientScope() clientErrorScope {
	return clientErrorScope{RequestModel: o.RequestModel, Secrets: o.ClientSafeSecrets, Terms: o.Terms}
}

// errImagesUpstreamErrorFrame：上游在 SSE 里发来了错误帧，已经给客户端写过**一帧**安全错误，
// 这条流到此为止（报告 M2 返工 3）。
//
// 主链把它当普通失败收口：不计成功、不计费、不记成功数窗口（与其它失败路径同一口径），
// 只是 writeImagesStreamFailure 认得它、不再补第二帧 —— 否则客户端会收到两帧错误。
var errImagesUpstreamErrorFrame = errors.New("upstream sent an SSE error event; the stream ended with one safe error frame")

// upstreamStreamFrameError 在哨兵之外带上游错误帧的原始诊断（Fusion 三轮中危 4）：
// 健康记账/内部裁判要按**原始分类**判定（政策拒绝不进熔断），通用哨兵把结构丢光了。
// errors.Is 仍命中 errImagesUpstreamErrorFrame（writeImagesStreamFailure 的认出不变）。
type upstreamStreamFrameError struct {
	diagnostic string
	// payload 是错误帧的完整原文（Fusion 三轮高危 2/中危 4）：内部裁判按原始
	// type/code/message 分类，提取过的 diagnostic 只剩一句 message、结构全丢。
	payload string
}

func (e *upstreamStreamFrameError) Error() string { return errImagesUpstreamErrorFrame.Error() }
func (e *upstreamStreamFrameError) Unwrap() error { return errImagesUpstreamErrorFrame }

// errUpstreamStreamFailedTerminal：responses 家族上游以 response.failed 终态正常收尾。
// 客户端已经看过完整帧（终态事件必须透传），但这次请求**不是成功**——成功/失败记账
// 要按失败（Fusion 三轮验收 TestRawCompactFailedTerminalDoesNotRecordSuccess）。
type upstreamStreamFailedTerminalError struct {
	payload string
}

func (e *upstreamStreamFailedTerminalError) Error() string {
	return "upstream stream ended with a failed terminal state"
}

// writeImagesStreamFailure 在**已经开给客户端**的图片 SSE 流上写一帧带内安全错误。
//
// 为什么不能沿用 resp.ErrorWithCode：图片流一旦被心跳或前导字节打开，状态行与响应头
// 早就发出去了（200 + text/event-stream），此时再写 JSON 错误体，客户端的 SSE 解析器
// 只会把它当坏帧——用户看到的是“流凭空断了”（报告 M2）。这里按主链已提交失败的同一
// 口径收尾：固定安全文案，不带任何渠道/上游身份。
//
// 客户端自己先断了（写失败）时什么都不写：那条路径的“错误”就是写不动本身。
func writeImagesStreamFailure(c *gin.Context, fwdErr error) {
	if c == nil || c.Writer == nil {
		return
	}
	if isClientAbortError(fwdErr) {
		return
	}
	if errors.Is(fwdErr, errImagesUpstreamErrorFrame) {
		// 上游错误帧那条路径已经写过一帧安全错误并主动结束了这条流：这里再补一帧就成了两帧。
		return
	}
	message := chatStreamFailureMessage(fwdErr)
	if strings.TrimSpace(message) == "" {
		message = "upstream stream failed"
	}
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    "upstream_error",
		},
	})
	if err != nil {
		return
	}
	if _, werr := c.Writer.Write(append(append([]byte("data: "), payload...), '\n', '\n')); werr != nil {
		_ = c.Error(werr)
		return
	}
	c.Writer.Flush()
}

// imagesSSEErrorPayload 判断一条上游 data: 载荷是不是**上游错误事件**，并取出它的诊断文案。
//
// 认得的形状：event: error（上游用事件名分开表达）、载荷带非空 error 字段（OpenAI /
// Gemini 兼容的 {"error":{"message":…}}）。诊断文案优先取 error.message，其次 error.status /
// error.type / 顶层 message / 顶层 type；什么都没有就回整段载荷（调用方会截断进日志）。
//
// 普通生图事件（image_generation.partial_image / completed…）一律返回 false，原样透传。
func imagesSSEErrorPayload(eventName string, payload []byte) (string, bool) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return "", false
	}
	namedError := strings.EqualFold(strings.TrimSpace(eventName), "error")
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Type    string          `json:"type"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		if namedError || imagesSSELooksLikeErrorText(trimmed) {
			return string(trimmed), true
		}
		return "", false
	}
	errorField := bytes.TrimSpace(envelope.Error)
	hasErrorField := len(errorField) > 0 && !bytes.Equal(errorField, []byte("null"))
	// 顶层 type:error（Anthropic 风格的 {"type":"error","message":…}）也是上游错误帧：
	// 它可能连 error 字段都没有，旧口径只认 event:error 和非空 error 字段，会把它当普通
	// 数据透传下去（报告 M2 返工 3）。
	typedError := strings.EqualFold(strings.TrimSpace(envelope.Type), "error")
	if !namedError && !hasErrorField && !typedError {
		return "", false
	}
	if hasErrorField {
		var object struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Status  string `json:"status"`
		}
		if json.Unmarshal(errorField, &object) == nil {
			for _, candidate := range []string{object.Message, object.Status, object.Type} {
				if value := strings.TrimSpace(candidate); value != "" {
					return value, true
				}
			}
		} else {
			var text string
			if json.Unmarshal(errorField, &text) == nil && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text), true
			}
		}
	}
	for _, candidate := range []string{envelope.Message, envelope.Type} {
		if value := strings.TrimSpace(candidate); value != "" {
			return value, true
		}
	}
	return string(trimmed), true
}

// imagesSSELooksLikeErrorText 是「整帧 JSON 解不开」时的兜底（报告 M2 返工 3）。
//
// 上游把一帧的 data 行拆成多行时，按 SSE 规则 join 回来的 JSON 可能在 token 中间多出一个
// 换行而解析不了；但错误信封的开头通常还是完整的。把空白压掉后按错误信封的几个固定
// 片段认一遍（{"error":null} 这类不算错误）。只用来判「这帧是不是错误」，诊断文案仍取
// 整帧原文。
func imagesSSELooksLikeErrorText(payload []byte) bool {
	compacted := make([]byte, 0, len(payload))
	for _, b := range payload {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		compacted = append(compacted, b)
	}
	for _, marker := range [][]byte{
		[]byte(`{"error":{`), []byte(`{"error":"`),
		[]byte(`,"error":{`), []byte(`,"error":"`),
		[]byte(`{"type":"error"`), []byte(`,"type":"error"`),
	} {
		if bytes.Contains(compacted, marker) {
			return true
		}
	}
	return false
}

// imagesSSEFrame 是图片链按**完整 SSE 帧**判定上游错误的缓冲（报告 M2 返工 2/3）。
//
// SSE 的一帧 = 上一处空行之后到下一个空行（帧边界）之间的所有行；data: 行可以有多条，
// 按规范用 "\n" 连起来才是这一帧的载荷。所以「event: 行 + 它后面的注释行/空行」与
// 「被拆成多行的错误 JSON」都只有到帧边界才看得全：逐行判定的旧写法既认不出拆开的
// 错误帧，又因为先把 event: / 半截 data 写了出去而收不回来（换候选时会留下半个 opener）。
type imagesSSEFrame struct {
	lines [][]byte
	data  [][]byte
	event string
	size  int
}

// imagesSSEFrameFlushBytes 是整帧缓冲的上限：正常一帧远小于它（一个 event + 一条 data）。
// 上游若一直不发帧边界（空行），攒到上限就先写出去，绝不无限占内存。
// Fusion 四轮中危 2：整帧上限与读取器行上限同源（maxSSEEventSize，默认 32 MiB，
// 合法大图片事件可达 10MB+，1 MiB 会误杀）。
// 终审中危：必须函数直读生效值——包级副本在 init() 应用环境变量覆盖之前就拍下了默认值，
// 配 64 MiB 时读取器 64、整帧仍 32。
func imagesSSEFrameFlushBytes() int { return maxSSEEventSize }

// add 收一行原始 SSE 行（含行尾换行，原样保留），并按 SSE 规则更新帧内事件名与载荷。
func (f *imagesSSEFrame) add(trimmed, line []byte) {
	f.lines = append(f.lines, line)
	f.size += len(line)
	switch {
	case bytes.HasPrefix(trimmed, []byte("event:")):
		f.event = strings.TrimSpace(string(trimmed[len("event:"):]))
	case bytes.HasPrefix(trimmed, []byte("data:")):
		f.data = append(f.data, bytes.TrimSpace(trimmed[len("data:"):]))
	}
}

func (f *imagesSSEFrame) empty() bool     { return len(f.lines) == 0 }
func (f *imagesSSEFrame) payload() []byte { return bytes.Join(f.data, []byte("\n")) }

// pendingEvent：这一帧只有 event: 外壳（及它后面的注释行/空行），还没有一条 data 行
// 确认它 —— 报告 M2 返工 2 定义的「未完成事件」。这类组在候选被换掉之前不写下游
// （由 flushFrame 扣进 pendingShell）：候选被放弃就整组丢掉，候选活下来就随后面那一帧
// 一起原样透传（报告 M2 返工 3：扣的只是被放弃候选的半 opener）。
//
// 注意帧内只要出现过一条 data 行（哪怕载荷是空的），这一帧就已经是「被确认的事件」，
// 事件名属于它，必须跟它一起透传。
func (f *imagesSSEFrame) pendingEvent() bool { return f.event != "" && len(f.data) == 0 }

func (f *imagesSSEFrame) reset() {
	f.lines = nil
	f.data = nil
	f.event = ""
	f.size = 0
}

// imagesSSEPendingEventLine 判定这一行要不要跟着已扣住的 event: 外壳继续扣着（报告 M2 返工 2）。
//
// event: 行与它后面的注释行、空行、id:/retry: 都属于**同一个尚未被 data 行确认的事件**：
// 只要还没见到 data 行，它们就一起扣在本地，换候选时整组丢弃。旧写法只扣 event: 那一行，
// 于是「event: x」+「: ping」里那句心跳已经把半个 opener 送出去了 —— 换家后新候选的 data
// 就套上了前一个家的事件名。
func imagesSSEPendingEventLine(trimmed []byte, holding bool) bool {
	if holding {
		return !bytes.HasPrefix(trimmed, []byte("data:"))
	}
	return bytes.HasPrefix(trimmed, []byte("event:"))
}

// imagesSSESafeErrorLine 把一条上游错误事件换成客户端只看安全文案的 SSE data 行。
//
// 形状用 OpenAI 的 {"error":{message,type,code}}（与 resp.OpenAIError 同一套词汇）：
// 客户端认得它、它也说不出来源。原始诊断已经由调用方写进内部日志。
func imagesSSESafeErrorLine(diagnostic string, scope clientErrorScope) []byte {
	message, ok := sanitizeClientErrorText(diagnostic, scope)
	if !ok || strings.HasPrefix(strings.TrimSpace(diagnostic), "{") {
		message = "upstream stream error"
	}
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    "upstream_error",
		},
	})
	if err != nil {
		return []byte("data: {\"error\":{\"message\":\"upstream stream error\",\"type\":\"upstream_error\",\"code\":\"upstream_error\"}}\n")
	}
	return append(append([]byte("data: "), payload...), '\n')
}
