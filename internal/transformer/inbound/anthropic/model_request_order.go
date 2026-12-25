package anthropic

import (
	"bytes"
	"encoding/json"
	"sort"
)

func topLevelKeyOrder(data []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return keys
		}
		key, ok := keyTok.(string)
		if !ok {
			return keys
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

// reorderTopLevelMembers re-emits a compact JSON object with its members in `order`.
// Members the client did not send (fields this relay adds) keep their relative position
// at the end. Values are copied byte for byte - only the member sequence changes.
func reorderTopLevelMembers(data []byte, order []string) []byte {
	if len(order) == 0 {
		return data
	}
	starts, closeBrace, ok := topLevelMembers(data)
	if !ok || len(starts) == 0 || closeBrace < 0 || closeBrace > len(data) {
		return data
	}
	type member struct {
		key   string
		start int
	}
	members := make([]member, 0, len(starts))
	for key, start := range starts {
		members = append(members, member{key: key, start: start})
	}
	sort.Slice(members, func(i, j int) bool { return members[i].start < members[j].start })

	text := make([]string, len(members))
	for i, mem := range members {
		end := closeBrace
		if i+1 < len(members) {
			end = members[i+1].start
		}
		if mem.start < 0 || end > len(data) || mem.start >= end {
			return data
		}
		// Every member but the last carries its separating comma.
		chunk := bytes.TrimRight(data[mem.start:end], ", \t\r\n")
		if len(chunk) == 0 {
			return data
		}
		text[i] = string(chunk)
	}

	rank := make(map[string]int, len(order))
	for i, key := range order {
		if _, seen := rank[key]; !seen {
			rank[key] = i
		}
	}
	idx := make([]int, len(members))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ra, oka := rank[members[idx[a]].key]
		rb, okb := rank[members[idx[b]].key]
		switch {
		case oka && okb:
			return ra < rb
		case oka:
			return true
		case okb:
			return false
		default:
			return false // neither key came from the client: keep the encoded order
		}
	})

	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, j := range idx {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(text[j])
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// messageRequestEncodedKeys reports the top-level keys MessageRequest models, plus the
// `tools` key whose presence is tracked separately by ForceEmptyTools rather than by the
// slice itself (an empty tools array is omitted by `omitempty`). Derived from the
// encoded struct rather than a hand-written list so a newly added field can never be
// misclassified as "unknown" and emitted twice.
func messageRequestEncodedKeys(m MessageRequest) map[string]struct{} {
	keys := map[string]struct{}{"tools": {}}
	type alias MessageRequest
	data, err := EncodeJSONNoHTMLEscape(alias(m))
	if err != nil {
		return keys
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return keys
	}
	for key := range obj {
		keys[key] = struct{}{}
	}
	return keys
}

func (m *MessageRequest) UnmarshalJSON(data []byte) error {
	type alias MessageRequest
	var parsed alias
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	*m = MessageRequest(parsed)
	m.KeyOrder = topLevelKeyOrder(data)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		// The typed decode above already accepted the object, so a failure here means the
		// raw view is unavailable, not that the request is malformed. Proceed without the
		// fidelity channel rather than rejecting an otherwise valid request.
		return nil
	}
	known := messageRequestEncodedKeys(*m)
	extra := make(map[string]json.RawMessage)
	for key, value := range raw {
		if _, ok := known[key]; ok {
			continue
		}
		if len(value) > 0 {
			extra[key] = append(json.RawMessage(nil), value...)
		}
	}
	if len(extra) > 0 {
		m.Extra = extra
	}
	return nil
}

// EncodeJSONNoHTMLEscape serialises v the way the CLI's own JSON serialiser does. Go's
// json.Marshal rewrites <, > and & as \u003c / \u003e / \u0026, which is a byte-level
// divergence from the body a genuine Claude CLI produces.
func EncodeJSONNoHTMLEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// jsonMemberStart walks back from the offset where a member's value begins to the
// opening quote of that member's key. The encoded object is compact and the top-level
// keys are plain identifiers, so the key string carries no escapes to step over.
func jsonMemberStart(data []byte, valueStart int64) int {
	i := int(valueStart) - 1
	skipSpace := func() {
		for i >= 0 && (data[i] == ' ' || data[i] == '\n' || data[i] == '\t' || data[i] == '\r') {
			i--
		}
	}
	skipSpace()
	if i >= 0 && data[i] == ':' {
		i--
	}
	skipSpace()
	// i now sits on the key's closing quote. Step inside the key and walk back to its
	// opening quote. Top-level keys are plain identifiers, so there are no escaped
	// quotes to step over.
	if i >= 0 && data[i] == '"' {
		i--
	}
	for i >= 0 && data[i] != '"' {
		i--
	}
	return i
}

// topLevelMembers reports where each top-level member of a compact JSON object begins,
// and the offset of the object's closing brace. Splice points are found by decoding the
// object rather than by searching for a key's text: a request whose prompt happens to
// contain `"stream":` must not be mistaken for the real field.
func topLevelMembers(data []byte) (map[string]int, int, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, 0, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, 0, false
	}
	starts := make(map[string]int)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, 0, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, 0, false
		}
		valueStart := dec.InputOffset()
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, 0, false
		}
		starts[key] = jsonMemberStart(data, valueStart)
	}
	closeOffset := bytes.LastIndexByte(data, '}')
	if closeOffset < 0 {
		return nil, 0, false
	}
	return starts, closeOffset, true
}
