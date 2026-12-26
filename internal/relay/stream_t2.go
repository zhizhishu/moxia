package relay

import (
	"bytes"
	"encoding/json"
	"strings"
)

// usageScannerT2 streams JSON structure (whole non-stream bodies split into
// arbitrary chunks, or one SSE frame payload per Feed) and captures only a real
// top-level "usage" object or a Responses envelope's response.usage. Keys
// inside strings/escaped strings and nested objects (meta.usage) are ignored.
// Every newly completed authoritative snapshot replaces the previous one
// (latest wins, not largest), so a smaller final usage replaces an estimate.
type usageScannerT2 struct {
	usage          *imagesUsage
	stack          []usageJSONFrame
	inString       bool
	escape         bool
	stringIsKey    bool
	keyBuf         []byte
	keyOverflow    bool
	inScalar       bool
	capturing      bool
	discardCapture bool
	captureBuf     bytes.Buffer
	maxCollectSize int
}
type usageJSONFrame struct {
	kind        byte // '{' or '['
	state       int  // object: 0=key/end 1=colon 2=value 3=comma/end; array: 0=value/end 3=comma/end
	path        string
	key         string
	captureRoot bool
}

const (
	usageJSONInvalidPath = "#"
	usageJSONMaxKeySize  = 4096
)

func newUsageScannerT2() *usageScannerT2 {
	return &usageScannerT2{maxCollectSize: 64 * 1024}
}
func (s *usageScannerT2) Feed(p []byte) {
	if s == nil || len(p) == 0 {
		return
	}
	for _, b := range p {
		if s.capturing && !s.discardCapture {
			if s.captureBuf.Len() < s.maxCollectSize {
				s.captureBuf.WriteByte(b)
			} else {
				s.discardCapture = true
				s.captureBuf.Reset()
			}
		}
		s.feedByte(b)
	}
}
func (s *usageScannerT2) feedByte(b byte) {
	if s.inString {
		if s.escape {
			if s.stringIsKey {
				s.appendKeyByte(b)
			}
			s.escape = false
			return
		}
		switch b {
		case '\\':
			if s.stringIsKey {
				s.appendKeyByte(b)
			}
			s.escape = true
		case '"':
			s.inString = false
			if s.stringIsKey {
				s.finishKey()
			} else {
				s.finishValue()
			}
		default:
			if s.stringIsKey {
				s.appendKeyByte(b)
			}
		}
		return
	}
	if s.inScalar {
		if !isJSONScalarTerminator(b) {
			if len(s.stack) == 0 && (b == '{' || b == '[' || b == '"') {
				s.inScalar = false
				s.feedByte(b)
			}
			return
		}
		s.inScalar = false
		s.finishValue()
		if usageJSONSpace(b) {
			return
		}
	}
	if usageJSONSpace(b) {
		return
	}
	if len(s.stack) == 0 {
		switch b {
		case '{':
			s.pushObject()
		case '[':
			s.pushArray()
		case '"':
			s.inString = true
			s.stringIsKey = false
		default:
			s.inScalar = isJSONScalarStart(b)
		}
		return
	}
	top := &s.stack[len(s.stack)-1]
	if top.kind == '{' {
		switch top.state {
		case 0:
			switch b {
			case '}':
				s.closeContainer()
			case '"':
				s.inString, s.stringIsKey = true, true
				s.keyBuf, s.keyOverflow = s.keyBuf[:0], false
			default:
				s.resetParser()
			}
		case 1:
			if b == ':' {
				top.state = 2
			} else {
				s.resetParser()
			}
		case 2:
			s.startValue(b)
		case 3:
			switch b {
			case ',':
				top.state, top.key = 0, ""
			case '}':
				s.closeContainer()
			default:
				s.resetParser()
			}
		}
		return
	}
	switch top.state {
	case 0:
		if b == ']' {
			s.closeContainer()
		} else {
			s.startValue(b)
		}
	case 3:
		switch b {
		case ',':
			top.state = 0
		case ']':
			s.closeContainer()
		default:
			s.resetParser()
		}
	}
}
func (s *usageScannerT2) startValue(b byte) {
	switch b {
	case '{':
		s.pushObject()
	case '[':
		s.pushArray()
	case '"':
		s.inString = true
		s.stringIsKey = false
	default:
		if isJSONScalarStart(b) {
			s.inScalar = true
		} else {
			s.resetParser()
		}
	}
}
func (s *usageScannerT2) appendKeyByte(b byte) {
	if s.keyOverflow {
		return
	}
	if len(s.keyBuf) >= usageJSONMaxKeySize {
		s.keyOverflow, s.keyBuf = true, s.keyBuf[:0]
		return
	}
	s.keyBuf = append(s.keyBuf, b)
}
func (s *usageScannerT2) finishKey() {
	key := ""
	if !s.keyOverflow {
		raw := make([]byte, 0, len(s.keyBuf)+2)
		raw = append(append(append(raw, '"'), s.keyBuf...), '"')
		_ = json.Unmarshal(raw, &key)
	}
	s.keyBuf, s.keyOverflow = s.keyBuf[:0], false
	if len(s.stack) == 0 {
		s.resetParser()
		return
	}
	top := &s.stack[len(s.stack)-1]
	if top.kind != '{' || top.state != 0 {
		s.resetParser()
		return
	}
	top.key, top.state = key, 1
}
func (s *usageScannerT2) finishValue() {
	if len(s.stack) == 0 {
		return
	}
	top := &s.stack[len(s.stack)-1]
	top.state = 3
	if top.kind == '{' {
		top.key = ""
	}
}
func (s *usageScannerT2) pushObject() {
	path := usageJSONInvalidPath
	if len(s.stack) == 0 {
		path = ""
	} else if top := &s.stack[len(s.stack)-1]; top.kind == '{' && top.path != usageJSONInvalidPath {
		if top.path == "" {
			path = top.key
		} else {
			path = top.path + "." + top.key
		}
	}
	capture := path == "usage" || path == "response.usage"
	s.stack = append(s.stack, usageJSONFrame{kind: '{', path: path, captureRoot: capture})
	if capture {
		s.capturing, s.discardCapture = true, false
		s.captureBuf.Reset()
		s.captureBuf.WriteByte('{')
	}
}
func (s *usageScannerT2) pushArray() {
	s.stack = append(s.stack, usageJSONFrame{kind: '[', path: usageJSONInvalidPath})
}
func (s *usageScannerT2) closeContainer() {
	if len(s.stack) == 0 {
		s.resetParser()
		return
	}
	frame := s.stack[len(s.stack)-1]
	s.stack = s.stack[:len(s.stack)-1]
	if frame.captureRoot {
		if s.capturing && !s.discardCapture {
			var u imagesUsage
			if err := json.Unmarshal(s.captureBuf.Bytes(), &u); err == nil {
				copied := u
				s.usage = &copied
			}
		}
		s.capturing, s.discardCapture = false, false
		s.captureBuf.Reset()
	}
	if len(s.stack) > 0 {
		s.finishValue()
	}
}
func (s *usageScannerT2) resetParser() {
	s.stack = s.stack[:0]
	s.inString, s.escape, s.stringIsKey, s.inScalar = false, false, false, false
	s.keyBuf, s.keyOverflow = s.keyBuf[:0], false
	s.capturing, s.discardCapture = false, false
	s.captureBuf.Reset()
}
func usageJSONSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
func isJSONScalarStart(b byte) bool {
	return b == '-' || b == '+' || (b >= '0' && b <= '9') || b == 't' || b == 'f' || b == 'n'
}
func isJSONScalarTerminator(b byte) bool {
	return usageJSONSpace(b) || b == ',' || b == '}' || b == ']'
}
func (s *usageScannerT2) Usage() *imagesUsage {
	if s == nil {
		return nil
	}
	return s.usage
}

// ssePayloadCarriesMeaningfulContent distinguishes real model output from empty
// openers/keepalives/usage-only frames (choices:[], role-only/empty delta,
// ping/response.created/message_start, [DONE]).
func ssePayloadCarriesMeaningfulContent(eventName string, payload []byte) bool {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || bytes.HasPrefix(trimmed, []byte("[DONE]")) {
		return false
	}
	if ev := strings.ToLower(strings.TrimSpace(eventName)); ev == "ping" || ev == "error" {
		return false
	}
	var p sseContentProbe
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return !sseEventNameIsNonContent(eventName)
	}
	typ := strings.ToLower(strings.TrimSpace(p.Type))
	if typ == "ping" || typ == "error" || sseEventNameIsNonContent(eventName) {
		return false
	}
	if strings.HasPrefix(typ, "image_generation.") {
		return true
	}
	if len(p.Error) > 0 && !bytes.Equal(bytes.TrimSpace(p.Error), []byte("null")) {
		return false
	}
	if p.Choices != nil {
		for _, c := range *p.Choices {
			if choiceHasContent(c) {
				return true
			}
		}
		return false
	}
	switch typ {
	case "response.created", "response.in_progress", "response.queued":
		return false
	case "response.completed", "response.failed", "response.incomplete":
		return p.Response != nil && responseHasContent(p.Response)
	}
	if len(p.Delta) > 0 && rawJSONHasContent(p.Delta) {
		return true
	}
	if len(p.Content) > 0 && rawJSONHasContent(p.Content) {
		return true
	}
	if p.Text != nil && strings.TrimSpace(*p.Text) != "" {
		return true
	}
	if p.OutputText != nil && strings.TrimSpace(*p.OutputText) != "" {
		return true
	}
	for _, msg := range []*sseMessageProbe{p.Message, p.Block, p.Item} {
		if messageHasContent(msg) {
			return true
		}
	}
	if p.Response != nil && responseHasContent(p.Response) {
		return true
	}
	if p.Object != nil || p.Usage != nil {
		return false
	}
	return true
}
func sseEventNameIsNonContent(eventName string) bool {
	switch strings.ToLower(strings.TrimSpace(eventName)) {
	case "ping", "error", "message_start", "message_delta", "message_stop",
		"content_block_stop", "response.created", "response.in_progress":
		return true
	}
	return false
}

type sseContentProbe struct {
	Type       string            `json:"type"`
	Object     *string           `json:"object"`
	Usage      json.RawMessage   `json:"usage"`
	Error      json.RawMessage   `json:"error"`
	Choices    *[]sseChoiceProbe `json:"choices"`
	Delta      json.RawMessage   `json:"delta"`
	Content    json.RawMessage   `json:"content"`
	Text       *string           `json:"text"`
	OutputText *string           `json:"output_text"`
	Message    *sseMessageProbe  `json:"message"`
	Block      *sseMessageProbe  `json:"content_block"`
	Item       *sseMessageProbe  `json:"item"`
	Response   *sseResponseProbe `json:"response"`
}
type sseChoiceProbe struct {
	Text    *string          `json:"text"`
	Delta   *sseMessageProbe `json:"delta"`
	Message *sseMessageProbe `json:"message"`
}

func choiceHasContent(c sseChoiceProbe) bool {
	if c.Text != nil && strings.TrimSpace(*c.Text) != "" {
		return true
	}
	return messageHasContent(c.Delta) || messageHasContent(c.Message)
}

type sseMessageProbe struct {
	Content          json.RawMessage   `json:"content"`
	Text             *string           `json:"text"`
	ReasoningContent *string           `json:"reasoning_content"`
	Reasoning        *string           `json:"reasoning"`
	Refusal          *string           `json:"refusal"`
	ToolCalls        []json.RawMessage `json:"tool_calls"`
	FunctionCall     json.RawMessage   `json:"function_call"`
	Images           []json.RawMessage `json:"images"`
	Audio            json.RawMessage   `json:"audio"`
	Type             string            `json:"type"`
	PartialJSON      *string           `json:"partial_json"`
	Thinking         *string           `json:"thinking"`
	Arguments        *string           `json:"arguments"`
}

func messageHasContent(m *sseMessageProbe) bool {
	if m == nil {
		return false
	}
	if strings.TrimSpace(m.Type) == "tool_use" {
		return true
	}
	if len(m.Content) > 0 && rawJSONHasContent(m.Content) {
		return true
	}
	for _, s := range []*string{m.Text, m.ReasoningContent, m.Reasoning, m.Refusal, m.PartialJSON, m.Thinking, m.Arguments} {
		if s != nil && strings.TrimSpace(*s) != "" {
			return true
		}
	}
	if len(m.ToolCalls) > 0 || len(m.Images) > 0 {
		return true
	}
	if len(m.FunctionCall) > 0 && !bytes.Equal(bytes.TrimSpace(m.FunctionCall), []byte("null")) {
		return true
	}
	return len(m.Audio) > 0 && !bytes.Equal(bytes.TrimSpace(m.Audio), []byte("null"))
}

type sseResponseProbe struct {
	Output     []sseMessageProbe `json:"output"`
	OutputText *string           `json:"output_text"`
	Content    json.RawMessage   `json:"content"`
	Text       *string           `json:"text"`
}

func responseHasContent(r *sseResponseProbe) bool {
	if r == nil {
		return false
	}
	if r.OutputText != nil && strings.TrimSpace(*r.OutputText) != "" {
		return true
	}
	if r.Text != nil && strings.TrimSpace(*r.Text) != "" {
		return true
	}
	if len(r.Content) > 0 && rawJSONHasContent(r.Content) {
		return true
	}
	for i := range r.Output {
		if messageHasContent(&r.Output[i]) {
			return true
		}
	}
	return false
}
func rawJSONHasContent(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return false
	}
	switch t[0] {
	case '"':
		var s string
		return json.Unmarshal(t, &s) == nil && strings.TrimSpace(s) != ""
	case '{':
		var m sseMessageProbe
		if json.Unmarshal(t, &m) == nil {
			return messageHasContent(&m)
		}
		return false
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(t, &items) != nil {
			return false
		}
		for _, item := range items {
			if rawJSONHasContent(item) {
				return true
			}
		}
		return false
	default:
		return true
	}
}
