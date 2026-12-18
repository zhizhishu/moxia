package drift

import (
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"
)

type ItemGrade struct {
	Passed    bool
	Invalid   bool
	Reason    string
	Extracted string
}

func invalid(reason string) ItemGrade { return ItemGrade{Invalid: true, Reason: reason} }

// IsTruncated covers the normalized and native length-stop spellings.
func IsTruncated(finishReason string) bool {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens", "max_output_tokens", "max_completion_tokens", "model_length", "incomplete":
		return true
	}
	return false
}

func Grade(questionID, text string, contentFromReasoning bool, finishReason string) ItemGrade {
	var key string
	for _, q := range fixed {
		if q.ID == questionID {
			key = q.answer
			break
		}
	}
	if key == "" {
		return invalid("unknown_question")
	}
	if contentFromReasoning {
		return invalid("reasoning_fallback")
	}
	if IsTruncated(finishReason) {
		return invalid("truncated")
	}
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "error", "failed", "cancelled", "canceled", "refusal", "content_filter", "safety", "tool_calls", "function_call":
		return invalid("unusable_finish")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return invalid("empty")
	}
	// The expected answers are at most a few words; do not parse or retain walls of text.
	if len(text) > 4096 || !utf8.ValidString(text) || !json.Valid([]byte(text)) {
		return invalid("invalid_format")
	}
	decode := func(s string) any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var v any
		_ = d.Decode(&v) // Both inputs already known to be valid JSON.
		return v
	}
	got, want := decode(text), decode(key)
	if !answerShape(got, want) {
		return invalid("invalid_format")
	}
	b, _ := json.Marshal(got)
	excerpt := []rune(string(b))
	if len(excerpt) > 96 {
		excerpt = append(excerpt[:95], '…')
	}
	if !reflect.DeepEqual(got, want) {
		return ItemGrade{Reason: "wrong_answer", Extracted: string(excerpt)}
	}
	return ItemGrade{Passed: true, Extracted: string(excerpt)}
}

// Every v1 array is homogeneous and its answer key is nonempty. Different
// lengths in a well-typed array are wrong answers, not parsing failures.
func answerShape(got, want any) bool {
	switch w := want.(type) {
	case json.Number:
		n, ok := got.(json.Number)
		return ok && !strings.ContainsAny(n.String(), ".Ee")
	case string:
		_, ok := got.(string)
		return ok
	case []any:
		a, ok := got.([]any)
		if !ok || len(w) == 0 {
			return false
		}
		for _, value := range a {
			if !answerShape(value, w[0]) {
				return false
			}
		}
		return true
	}
	return false
}
