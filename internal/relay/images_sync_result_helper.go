package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 同步生图的「实际交付」计量（D-IMG-P1-5 / P2-6）。
//
// 只做计数：不改协议，也**不**限制/截断下游写出的任何字节。计费要的是「客户端到底收到
// 了几张**可举证**的完整图」，所以口径是证据制，不是请求量：
//   - 非流式：交付的整段字节必须是合法 JSON；普通响应只认 data[] 里每一项（非空且真的
//     是 base64 的 b64_json，或可下载的 http(s) URL）。截断/非法 JSON、空 data、非空
//     error 信封、帮助链接/元数据一律 0。
//   - 流式：只认**完整帧**（读到帧边界空行）：帧载荷必须是合法 JSON；completed 事件按
//     data[]（没有 data 时允许顶层单图）计数；没有完成标记时只认显式 data[] 引出的完整
//     图片信封；partial/preview/progress/error 帧、任意 URL 事件、半帧一律 0。
//   - 只有真的写下游成功（Write 返回 n>0）的字节才进计数：写失败 = 客户端没拿到。
//
// 计数缓冲有上限，超过就**停止计数**（不可举证）：按张价 0 元，token 价按 usage 照旧；
// 这一单的日志/账单不会因为「数不出来」退回请求 n。下游内容不受任何影响。
//
// 计数量最终落到 imagesRelayMetrics.deliveredImages：成功按它收费，上游交过至少一张
// 完整图再断流时按它结算实际交付（见 BillDeliveredOnFailure）。

// imagesJSONCountBufferMax 是非流式交付计数缓冲的上限：**独立于** SSE 单帧上限
// （maxSSEEventSize），因为 n<=10 的 4K b64 响应常见 36–40 MiB，合法却会被 32 MiB 误判。
// 超过这个上限时只放弃计数（按张价 0 元），绝不 cap/截断下游已写出的字节。
const imagesJSONCountBufferMax = 128 << 20

// imagesJSONImageCount 数一段 OpenAI Images JSON 里可举证的图片数。
// allowTopLevel 只在「已确认是图片 completed 事件」的 SSE 帧里为 true：普通 JSON 响应
// 的顶层 url/b64 不可信（帮助链接/元数据也能长这样），必须有 data[]。
func imagesJSONImageCount(body []byte, allowTopLevel bool) int {
	if len(bytes.TrimSpace(body)) == 0 || !json.Valid(body) {
		// S1：截断/非法 JSON（上游中途断流）一张都不算。
		return 0
	}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		URL   string          `json:"url"`
		B64   string          `json:"b64_json"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return 0
	}
	// 与异步结果校验同一口径：任何**非 null** 的 error 都是错误体（含 "" 与 {}）。
	if errorField := bytes.TrimSpace(envelope.Error); len(errorField) > 0 && !bytes.Equal(errorField, []byte("null")) {
		return 0
	}
	if data := bytes.TrimSpace(envelope.Data); len(data) > 0 && !bytes.Equal(data, []byte("null")) {
		// 有 data 就以 data 为准（空数组 = 0 张）；不扫其它键（S4）。
		return imagesJSONDataImageCount(data)
	}
	if allowTopLevel && imagesJSONItemIsImage(envelope.URL, envelope.B64) {
		return 1
	}
	return 0
}

// ImagesJSONDeliveredImageCount 数一段普通 Images JSON（非流式响应体）里可举证的图片数。
func ImagesJSONDeliveredImageCount(body []byte) int {
	return imagesJSONImageCount(body, false)
}

// imagesJSONDataImageCount 数 data[] 里每一项（对象形状或单个对象也支持）。
func imagesJSONDataImageCount(raw json.RawMessage) int {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err == nil {
		count := 0
		for _, item := range items {
			if imagesJSONRawItemIsImage(item) {
				count++
			}
		}
		return count
	}
	if imagesJSONRawItemIsImage(raw) {
		return 1
	}
	return 0
}

func imagesJSONRawItemIsImage(raw json.RawMessage) bool {
	var item struct {
		URL string `json:"url"`
		B64 string `json:"b64_json"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return false
	}
	return imagesJSONItemIsImage(item.URL, item.B64)
}

// imagesJSONItemIsImage 判一项是不是一张可交付的图：非空且**真的**是 base64 的
// b64_json，或非空且为可下载 http(s) 地址的 url。两种形态同时给也只算一张。
// 复用异步任务同一套校验（imageTaskValidBase64Image / imageTaskValidHTTPURL），
// 所以 "!!!"、占位符、相对路径、data: URI 都不算图（S2）。
func imagesJSONItemIsImage(rawURL, rawB64 string) bool {
	if b64 := strings.TrimSpace(rawB64); b64 != "" && imageTaskValidBase64Image(b64) {
		return true
	}
	if u := strings.TrimSpace(rawURL); u != "" && imageTaskValidHTTPURL(u) {
		return true
	}
	return false
}

// imagesSSEDeliveryScanner 把写给下游的 SSE 字节切成**完整帧**再判：一帧 = 帧边界
// （空行）之前的所有行；帧内多条 data 行按 SSE 规范用 "\n" 连接。没收齐/超限的帧不计数。
type imagesSSEDeliveryScanner struct {
	line      []byte
	event     string
	payload   []byte
	hasData   bool
	oversized bool
	images    int
	frames    int
	// seen 记已完成帧的稳定标识，重复投递的同一张图不重复收费（无标识的帧不去重）。
	seen map[string]struct{}
}

func (s *imagesSSEDeliveryScanner) feed(chunk []byte) {
	limit := imagesSSEFrameFlushBytes()
	for len(chunk) > 0 {
		idx := bytes.IndexByte(chunk, '\n')
		if idx < 0 {
			s.line = append(s.line, chunk...)
			if len(s.line) > limit {
				// 一直没有行尾：这不可能是一帧合法图片事件，丢掉等下一行头。
				s.line = nil
				s.oversized = true
			}
			return
		}
		s.line = append(s.line, chunk[:idx]...)
		s.addLine(bytes.TrimRight(s.line, "\r"))
		s.line = s.line[:0]
		chunk = chunk[idx+1:]
	}
}

func (s *imagesSSEDeliveryScanner) addLine(line []byte) {
	if len(line) == 0 {
		s.endFrame()
		return
	}
	if s.oversized {
		// S5：超限帧不再累积任何行，等帧边界把它整帧丢掉。
		return
	}
	switch {
	case bytes.HasPrefix(line, []byte("event:")):
		s.event = strings.TrimSpace(string(line[len("event:"):]))
	case bytes.HasPrefix(line, []byte("data:")):
		if s.hasData {
			s.payload = append(s.payload, '\n')
		}
		s.payload = append(s.payload, bytes.TrimSpace(line[len("data:"):])...)
		s.hasData = true
		if len(s.payload) > imagesSSEFrameFlushBytes() {
			s.oversized = true
			s.payload = nil
		}
	}
}

func (s *imagesSSEDeliveryScanner) endFrame() {
	if s.hasData && !s.oversized {
		if n, full := ImagesSSEFrameImageCount(s.event, s.payload); full {
			if identity := imagesSSEFrameIdentity(s.event, s.payload); identity != "" {
				if s.seen == nil {
					s.seen = make(map[string]struct{}, 4)
				}
				if _, duplicate := s.seen[identity]; duplicate {
					n = 0
				}
				s.seen[identity] = struct{}{}
			}
			if n > 0 {
				s.frames++
				s.images += n
			}
		}
	}
	s.event = ""
	s.payload = s.payload[:0]
	s.hasData = false
	s.oversized = false
}

// imagesSSEFrameIdentity 只在载荷带稳定标识时返回去重键（上游重复投递同一 completed
// 事件不该重复收费）：id / image_id / (index, created_at) 任一存在即可；都没有就返回
// ""，无从去重，按原样计。
func imagesSSEFrameIdentity(eventName string, payload []byte) string {
	var envelope struct {
		ID        string `json:"id"`
		ImageID   string `json:"image_id"`
		Index     *int   `json:"index"`
		CreatedAt int64  `json:"created_at"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(eventName))
	sum := sha256.Sum256(bytes.TrimSpace(payload))
	digest := "|sha:" + hex.EncodeToString(sum[:])
	if id := strings.TrimSpace(envelope.ID); id != "" {
		return name + "|id:" + id + digest
	}
	if id := strings.TrimSpace(envelope.ImageID); id != "" {
		return name + "|image:" + id + digest
	}
	if envelope.Index != nil {
		return name + "|index:" + strconv.Itoa(*envelope.Index) + ":" + strconv.FormatInt(envelope.CreatedAt, 10) + digest
	}
	return ""
}

// ImagesSSEFrameImageCount 判一帧 SSE 是不是「上游交付了图片」的帧，并数出这一帧里有
// 几张可举证的图：载荷必须是合法 JSON；partial/preview/progress/incomplete 与错误帧
// 一律不算；completed 事件按 data[]（无 data 时允许顶层单图）计数；没有完成标记时只认
// 显式 data[] 引出的完整图片信封（任意 URL 事件不算）。
func ImagesSSEFrameImageCount(eventName string, payload []byte) (images int, fullFrame bool) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) || !json.Valid(trimmed) {
		return 0, false
	}
	if _, isError := imagesSSEErrorPayload(eventName, trimmed); isError {
		return 0, false
	}
	var envelope struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(trimmed, &envelope)
	name := strings.ToLower(strings.TrimSpace(eventName))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(envelope.Type))
	}
	for _, marker := range []string{"partial", "preview", "progress", "in_progress", "incomplete"} {
		if strings.Contains(name, marker) {
			return 0, false
		}
	}
	count := imagesJSONImageCount(trimmed, strings.Contains(name, "completed"))
	if count <= 0 {
		return 0, false
	}
	return count, true
}

// imagesDeliveryMode 决定交付计数器怎么读下游字节。
type imagesDeliveryMode int

const (
	imagesDeliveryModeSSE imagesDeliveryMode = iota
	imagesDeliveryModeJSON
)

// imagesJSONDeliveryScanner 缓存写给下游的 JSON 字节（有上限），交付结束时整段校验并
// 数图。不解析半截 JSON = 不把截断的响应算成交付（S1）。limit 可注入（测试用小值，
// 生产用 imagesJSONCountBufferMax）。
type imagesJSONDeliveryScanner struct {
	limit     int
	buf       []byte
	truncated bool
	counted   bool
	images    int
}

func (s *imagesJSONDeliveryScanner) bufferLimit() int {
	if s.limit > 0 {
		return s.limit
	}
	return imagesJSONCountBufferMax
}

func (s *imagesJSONDeliveryScanner) feed(chunk []byte) {
	if s.truncated || s.counted || len(chunk) == 0 {
		return
	}
	if limit := s.bufferLimit(); len(s.buf)+len(chunk) > limit {
		// 超过计数缓冲上限：停止累积（下游字节不受影响），这一单按不可举证处理。
		// 只记上限与结果，不记任何响应内容。
		s.truncated = true
		s.buf = nil
		log.Warnf("images delivery counter: non-stream body exceeded %d bytes, delivered count not provable; per-image billing falls back to 0", limit)
		return
	}
	s.buf = append(s.buf, chunk...)
}

// count 在交付结束时算一次并把缓冲释放（重复调用返回同一结果）。
func (s *imagesJSONDeliveryScanner) count() int {
	if s.counted {
		return s.images
	}
	s.counted = true
	if s.truncated {
		s.buf = nil
		return 0
	}
	s.images = ImagesJSONDeliveredImageCount(s.buf)
	s.buf = nil
	return s.images
}

// imagesDeliveryRecorder 包住 gin.ResponseWriter，只统计真的写给下游成功的字节里
// 有多少张可举证的完整图片。它不改变任何写行为（Write 原样转发并原样返回 n/err），
// 调用方用完把 c.Writer 换回 ResponseWriter 即可。
type imagesDeliveryRecorder struct {
	gin.ResponseWriter
	mode imagesDeliveryMode
	sse  imagesSSEDeliveryScanner
	json imagesJSONDeliveryScanner
}

func newImagesSSEDeliveryRecorder(w gin.ResponseWriter) *imagesDeliveryRecorder {
	return &imagesDeliveryRecorder{ResponseWriter: w, mode: imagesDeliveryModeSSE}
}

func newImagesJSONDeliveryRecorder(w gin.ResponseWriter) *imagesDeliveryRecorder {
	return &imagesDeliveryRecorder{ResponseWriter: w, mode: imagesDeliveryModeJSON}
}

func (r *imagesDeliveryRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseWriter.Write(p)
	if n > 0 && n <= len(p) {
		if r.mode == imagesDeliveryModeSSE {
			r.sse.feed(p[:n])
		} else {
			r.json.feed(p[:n])
		}
	}
	return n, err
}

// WriteString 走 Write，避免被包住的 writer 用 WriteString 写正文时绕过计数。
func (r *imagesDeliveryRecorder) WriteString(s string) (int, error) {
	return r.Write([]byte(s))
}

// DeliveredImages 是这次尝试真的交付给客户端的、可举证的完整图片张数。
func (r *imagesDeliveryRecorder) DeliveredImages() int {
	if r == nil {
		return 0
	}
	if r.mode == imagesDeliveryModeSSE {
		return r.sse.images
	}
	return r.json.count()
}

// DeliveredFrames 是交付过的完整图片帧数（日志/调试用）。
func (r *imagesDeliveryRecorder) DeliveredFrames() int {
	if r == nil || r.mode != imagesDeliveryModeSSE {
		return 0
	}
	return r.sse.frames
}
