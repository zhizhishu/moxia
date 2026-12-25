package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// projectNativeResponsesEventData applies the same client-visible projection as
// projectClientResponse to a native Responses SSE JSON payload: model becomes the
// client-requested public name, service_tier and system_fingerprint are removed.
// Only fields that actually change are rewritten; a no-op returns the input bytes.
func projectNativeResponsesEventData(data, alias string) (string, bool, error) {
	return projectNativeResponsesEventDataFrozen(data, alias, nil)
}

func projectNativeResponsesEventDataFrozen(data, alias string, frozen *clientEnvelope) (string, bool, error) {
	return projectNativeResponsesEventDataFrozenKeep(data, alias, frozen, false)
}

func projectNativeResponsesEventDataFrozenKeep(data, alias string, frozen *clientEnvelope, keepIdentity bool) (string, bool, error) {
	raw := []byte(data)
	start := 0
	for start < len(raw) && isJSONSpace(raw[start]) {
		start++
	}
	if start >= len(raw) || raw[start] != '{' {
		return data, false, nil
	}
	end, err := scanJSONValue(raw, start)
	if err != nil {
		return "", false, err
	}
	projected, changed, err := projectJSONObject(raw[start:end], alias, frozen, false, keepIdentity)
	if err != nil {
		return "", false, err
	}
	if !changed {
		return data, false, nil
	}
	out := make([]byte, 0, len(raw)+len(projected)-(end-start))
	out = append(out, raw[:start]...)
	out = append(out, projected...)
	out = append(out, raw[end:]...)
	return string(out), true, nil
}

func nativeResponsesEventEnvelope(data string) (string, int64) {
	var probe struct {
		Response *struct {
			ID        string          `json:"id"`
			CreatedAt json.RawMessage `json:"created_at"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &probe); err != nil || probe.Response == nil {
		return "", 0
	}
	return strings.TrimSpace(probe.Response.ID), parseNativeJSONInt64(probe.Response.CreatedAt)
}

func parseNativeJSONInt64(raw json.RawMessage) int64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0
	}
	if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(string(trimmed), 64); err == nil && f == f && f > -1e18 && f < 1e18 {
		return int64(f)
	}
	return 0
}

func jsonNumberEqualsInt(raw []byte, want int64) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return n == want
	}
	if f, err := strconv.ParseFloat(string(trimmed), 64); err == nil && f == f && f > -1e18 && f < 1e18 {
		return int64(f) == want
	}
	return false
}

type nativeJSONField struct {
	leadStart  int
	keyStart   int
	valueStart int
	valueEnd   int
	trailEnd   int
	key        string
}

func projectJSONObject(raw []byte, alias string, frozen *clientEnvelope, inResponse bool, keepIdentity bool) ([]byte, bool, error) {
	fields, err := parseNativeJSONObject(raw)
	if err != nil {
		return nil, false, err
	}
	type replacement struct {
		start int
		end   int
		value []byte
	}
	var replacements []replacement
	kept := make([]nativeJSONField, 0, len(fields))
	changed, removed := false, false
	seenID, seenCreated := false, false
	for _, field := range fields {
		var newValue []byte
		switch field.key {
		case "model":
			if alias != "" && !jsonStringEquals(raw[field.valueStart:field.valueEnd], alias) {
				encoded, err := json.Marshal(alias)
				if err != nil {
					return nil, false, err
				}
				newValue = encoded
			}
		case "service_tier", "system_fingerprint":
			if !keepIdentity {
				removed, changed = true, true
				continue
			}
		case "id":
			seenID = true
			if inResponse && frozen != nil && frozen.ID != "" && !jsonStringEquals(raw[field.valueStart:field.valueEnd], frozen.ID) {
				encoded, err := json.Marshal(frozen.ID)
				if err != nil {
					return nil, false, err
				}
				newValue = encoded
			}
		case "created_at":
			seenCreated = true
			if inResponse && frozen != nil && frozen.Created > 0 && !jsonNumberEqualsInt(raw[field.valueStart:field.valueEnd], frozen.Created) {
				newValue = []byte(strconv.FormatInt(frozen.Created, 10))
			}
		case "response":
			value := raw[field.valueStart:field.valueEnd]
			if len(value) > 0 && value[0] == '{' {
				nested, nestedChanged, err := projectJSONObject(value, alias, frozen, true, keepIdentity)
				if err != nil {
					return nil, false, err
				}
				if nestedChanged {
					newValue = nested
				}
			}
		}
		if newValue != nil {
			changed = true
			replacements = append(replacements, replacement{field.valueStart, field.valueEnd, newValue})
		}
		kept = append(kept, field)
	}
	insertID := inResponse && frozen != nil && frozen.ID != "" && !seenID
	insertCreated := inResponse && frozen != nil && frozen.Created > 0 && !seenCreated
	if insertID || insertCreated {
		changed = true
	}
	if !changed {
		return raw, false, nil
	}
	writeFrozenFields := func(out *bytes.Buffer, hasFields bool) error {
		if insertID {
			if hasFields {
				out.WriteByte(',')
			}
			encoded, err := json.Marshal(frozen.ID)
			if err != nil {
				return err
			}
			out.WriteString(`"id":`)
			out.Write(encoded)
			hasFields = true
		}
		if insertCreated {
			if hasFields {
				out.WriteByte(',')
			}
			out.WriteString(`"created_at":`)
			out.WriteString(strconv.FormatInt(frozen.Created, 10))
		}
		return nil
	}
	if !removed {
		var out bytes.Buffer
		cursor := 0
		for _, edit := range replacements {
			out.Write(raw[cursor:edit.start])
			out.Write(edit.value)
			cursor = edit.end
		}
		tail := raw[cursor:]
		if insertID || insertCreated {
			if len(tail) == 0 || tail[len(tail)-1] != '}' {
				return nil, false, fmt.Errorf("invalid native responses event object tail")
			}
			out.Write(tail[:len(tail)-1])
			if err := writeFrozenFields(&out, len(fields) > 0); err != nil {
				return nil, false, err
			}
			out.WriteByte('}')
			return out.Bytes(), true, nil
		}
		out.Write(tail)
		return out.Bytes(), true, nil
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for i, field := range kept {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(raw[field.leadStart:field.keyStart])
		out.Write(raw[field.keyStart:field.valueStart])
		value := raw[field.valueStart:field.valueEnd]
		for _, edit := range replacements {
			if edit.start == field.valueStart {
				value = edit.value
				break
			}
		}
		out.Write(value)
		out.Write(raw[field.valueEnd:field.trailEnd])
	}
	if err := writeFrozenFields(&out, len(kept) > 0); err != nil {
		return nil, false, err
	}
	out.WriteByte('}')
	return out.Bytes(), true, nil
}

func parseNativeJSONObject(raw []byte) ([]nativeJSONField, error) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, fmt.Errorf("invalid native responses event object")
	}
	var fields []nativeJSONField
	i := 1
	for {
		leadStart := i
		i = skipJSONSpace(raw, i)
		if i >= len(raw) {
			return nil, fmt.Errorf("unterminated native responses event object")
		}
		if raw[i] == '}' {
			return fields, nil
		}
		keyStart := i
		keyEnd, err := scanJSONString(raw, i)
		if err != nil {
			return nil, err
		}
		var key string
		if err := json.Unmarshal(raw[keyStart:keyEnd], &key); err != nil {
			return nil, err
		}
		i = skipJSONSpace(raw, keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return nil, fmt.Errorf("invalid native responses event field")
		}
		i = skipJSONSpace(raw, i+1)
		valueStart := i
		valueEnd, err := scanJSONValue(raw, i)
		if err != nil {
			return nil, err
		}
		i = skipJSONSpace(raw, valueEnd)
		if i >= len(raw) {
			return nil, fmt.Errorf("unterminated native responses event object")
		}
		field := nativeJSONField{
			leadStart: leadStart, keyStart: keyStart, valueStart: valueStart,
			valueEnd: valueEnd, trailEnd: i, key: key,
		}
		switch raw[i] {
		case '}':
			return append(fields, field), nil
		case ',':
			fields = append(fields, field)
			i++
		default:
			return nil, fmt.Errorf("invalid native responses event separator")
		}
	}
}

func scanJSONString(raw []byte, i int) (int, error) {
	if i >= len(raw) || raw[i] != '"' {
		return 0, fmt.Errorf("invalid JSON string")
	}
	i++
	for i < len(raw) {
		switch raw[i] {
		case '\\':
			i += 2
			continue
		case '"':
			return i + 1, nil
		}
		i++
	}
	return 0, fmt.Errorf("unterminated JSON string")
}

func scanJSONValue(raw []byte, i int) (int, error) {
	if i >= len(raw) {
		return 0, fmt.Errorf("invalid JSON value")
	}
	switch raw[i] {
	case '"':
		return scanJSONString(raw, i)
	case '{', '[':
		depth := 0
		for i < len(raw) {
			switch raw[i] {
			case '"':
				end, err := scanJSONString(raw, i)
				if err != nil {
					return 0, err
				}
				i = end
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, nil
				}
			}
			i++
		}
		return 0, fmt.Errorf("unterminated JSON container")
	default:
		start := i
		for i < len(raw) && !isJSONDelimiter(raw[i]) {
			i++
		}
		if i == start || !json.Valid(raw[start:i]) {
			return 0, fmt.Errorf("invalid JSON literal")
		}
		return i, nil
	}
}

func jsonStringEquals(raw []byte, want string) bool {
	if len(raw) == 0 || raw[0] != '"' {
		return false
	}
	var got string
	if err := json.Unmarshal(raw, &got); err != nil {
		return false
	}
	return got == want
}

func skipJSONSpace(raw []byte, i int) int {
	for i < len(raw) && isJSONSpace(raw[i]) {
		i++
	}
	return i
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func isJSONDelimiter(b byte) bool {
	return isJSONSpace(b) || b == ',' || b == ']' || b == '}'
}
