package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func readLineLimited(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		part, err := br.ReadSlice('\n')
		out = append(out, part...)
		if len(out) > limit {
			return nil, fmt.Errorf("sse line exceeds limit %d bytes", limit)
		}
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// 允许返回已读部分 + err（调用方按 err 处理）
		return out, err
	}
}

type responsesIDScanner struct {
	buf bytes.Buffer
	id  string
	max int
}

func newResponsesIDScanner() *responsesIDScanner {
	return &responsesIDScanner{max: 256 * 1024}
}

func (s *responsesIDScanner) Feed(p []byte) {
	if s == nil || s.id != "" || len(p) == 0 {
		return
	}
	if s.buf.Len()+len(p) > s.max {
		return
	}
	_, _ = s.buf.Write(p)
	s.FeedJSONPayload(s.buf.Bytes())
}

func (s *responsesIDScanner) FeedJSONPayload(payload []byte) {
	if s == nil || s.id != "" || len(payload) == 0 || len(payload) > s.max {
		return
	}
	if id := responsesIDFromPayload(payload); id != "" {
		s.id = id
	}
}

func (s *responsesIDScanner) ID() string {
	if s == nil {
		return ""
	}
	return s.id
}

func responsesIDFromPayload(payload []byte) string {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || bytes.HasPrefix(payload, []byte("[DONE]")) {
		return ""
	}
	var envelope struct {
		ID       string `json:"id"`
		Response *struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return ""
	}
	if id := strings.TrimSpace(envelope.ID); id != "" {
		return id
	}
	if envelope.Response != nil {
		return strings.TrimSpace(envelope.Response.ID)
	}
	return ""
}

// sanitizeResponsesFailedFrameLines：response.failed 终态帧写出前，把嵌套 error.message
// 换成 clientSafeUpstreamMessage 打码后的安全文案（Fusion 四轮高危 1）：终态帧本身必须透传
// （客户端靠它知道生成失败），但上游塞进去的原文 message 不能泄密。输出压缩成单行 data，
// event: 行保留，帧内注释行丢弃（终态帧里没有需要保真的注释语义）。
func sanitizeResponsesFailedFrameLines(lines [][]byte, payload []byte, secrets []string) [][]byte {
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return lines
	}
	response, ok := doc["response"].(map[string]any)
	if !ok {
		return lines
	}
	errObj, ok := response["error"].(map[string]any)
	if !ok {
		return lines
	}
	message, _ := errObj["message"].(string)
	if strings.TrimSpace(message) == "" {
		return lines
	}
	errObj["message"] = clientSafeUpstreamMessage(message, secrets...)
	out, err := json.Marshal(doc)
	if err != nil {
		return lines
	}
	var rewritten [][]byte
	for _, line := range lines {
		trimmed := bytes.TrimRight(line, "\r\n")
		if bytes.HasPrefix(trimmed, []byte("event:")) {
			rewritten = append(rewritten, line)
		}
	}
	rewritten = append(rewritten, append(append([]byte("data: "), out...), '\n'))
	rewritten = append(rewritten, []byte("\n"))
	return rewritten
}

// responsesSSEFailedPayload：终态里的失败态（response.failed）。incomplete 不算失败——
// 它是有产出的截断收尾，口径与成功/失败记账分开。
func responsesSSEFailedPayload(event string, payload []byte) bool {
	if strings.TrimSpace(event) == "response.failed" {
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	return strings.TrimSpace(envelope.Type) == "response.failed"
}

func responsesSSETerminalPayload(event string, payload []byte) bool {
	if strings.HasPrefix(strings.TrimSpace(string(payload)), "[DONE]") {
		return true
	}
	event = strings.TrimSpace(event)
	switch event {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	switch strings.TrimSpace(envelope.Type) {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	default:
		return false
	}
}

type usageScanner struct {
	matchIdx       int
	waitForObject  bool
	collecting     bool
	braceDepth     int
	inString       bool
	escape         bool
	buf            bytes.Buffer
	usage          *imagesUsage
	done           bool
	maxCollectSize int
}

func newUsageScanner() *usageScanner {
	return &usageScanner{maxCollectSize: 64 * 1024}
}

// Feed 逐字节扫描输入，定位 "usage":{...} 并仅解析 usage 子对象。
// 该实现用于避免整体 json.Unmarshal 造成 b64_json 巨大内存分配。
func (s *usageScanner) Feed(p []byte) {
	if s.done || len(p) == 0 {
		return
	}
	const pat = `"usage":`

	for _, b := range p {
		if s.done {
			return
		}

		if s.collecting {
			if s.buf.Len() >= s.maxCollectSize {
				s.collecting = false
				s.done = true
				return
			}
			s.buf.WriteByte(b)

			if s.inString {
				if s.escape {
					s.escape = false
				} else if b == '\\' {
					s.escape = true
				} else if b == '"' {
					s.inString = false
				}
				continue
			}

			if b == '"' {
				s.inString = true
				continue
			}

			switch b {
			case '{':
				s.braceDepth++
			case '}':
				s.braceDepth--
				if s.braceDepth == 0 {
					var u imagesUsage
					if err := json.Unmarshal(s.buf.Bytes(), &u); err == nil {
						s.usage = &u
					}
					s.done = true
					s.collecting = false
					return
				}
			}
			continue
		}

		if s.waitForObject {
			if b == '{' {
				s.collecting = true
				s.braceDepth = 1
				s.buf.Reset()
				s.buf.WriteByte('{')
				s.inString = false
				s.escape = false
				s.waitForObject = false
				continue
			}
			// 跳过空白，遇到其他字符则放弃
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			s.waitForObject = false
			continue
		}

		// 匹配 "usage":
		if b == pat[s.matchIdx] {
			s.matchIdx++
			if s.matchIdx == len(pat) {
				s.waitForObject = true
				s.matchIdx = 0
			}
			continue
		}

		// 失败回退：若当前字符可能是 pat[0]，则 matchIdx=1
		if b == pat[0] {
			s.matchIdx = 1
		} else {
			s.matchIdx = 0
		}
	}
}

func (s *usageScanner) Usage() *imagesUsage {
	return s.usage
}
