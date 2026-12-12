package relay

// Redaction audit capture helpers: the outbound-text projection used to locate a
// placeholder's context window and the detector recorded by the redaction core.

import (
	"strings"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/redact"
)

// redactAuditOutboundText projects the text-bearing fields this attempt sends to
// the upstream AFTER redaction (messages, tool arguments, stop sequences,
// instructions, raw responses input). It is used only to locate a placeholder's
// context window and to detect a surviving raw value.
func (ra *relayAttempt) redactAuditOutboundText() string {
	req := ra.internalRequest
	if req == nil {
		return ""
	}
	var b strings.Builder
	for _, msg := range req.Messages {
		if msg.Content.Content != nil {
			b.WriteString(*msg.Content.Content)
			b.WriteByte('\n')
		}
		for _, part := range msg.Content.MultipleContent {
			if part.Text != nil {
				b.WriteString(*part.Text)
				b.WriteByte('\n')
			}
		}
		for _, call := range msg.ToolCalls {
			b.WriteString(call.Function.Arguments)
			b.WriteByte('\n')
		}
		if msg.FunctionCall != nil {
			b.WriteString(msg.FunctionCall.Arguments)
			b.WriteByte('\n')
		}
	}
	if req.Stop != nil {
		if req.Stop.Stop != nil {
			b.WriteString(*req.Stop.Stop)
			b.WriteByte('\n')
		}
		for _, stop := range req.Stop.MultipleStop {
			b.WriteString(stop)
			b.WriteByte('\n')
		}
	}
	if req.ResponsesInstructions != nil {
		b.WriteString(*req.ResponsesInstructions)
		b.WriteByte('\n')
	}
	if len(req.ResponsesInputRaw) > 0 {
		b.Write(req.ResponsesInputRaw)
		b.WriteByte('\n')
	}
	return b.String()
}

// redactAuditSnippetsFromPairs picks up to RedactEventMaxSnippets raw→placeholder
// samples (mint order) with the context window taken from the REDACTED text this
// attempt is about to send upstream. Detectors cover ALL tracked pairs, not only
// the samples. The caller must invoke it while internalRequest still holds the
// redacted fields (see redactAuditAfterScan).
func redactAuditSnippetsFromPairs(pairs []redact.AuditPair, outbound string) ([]dbmodel.RedactSnippet, []string) {
	snippets := make([]dbmodel.RedactSnippet, 0, dbmodel.RedactEventMaxSnippets)
	seen := make(map[string]bool, len(dbmodel.RedactFlagLetters))
	for _, pair := range pairs {
		detector := pair.Detector
		if detector != "" {
			seen[detector] = true
		}
		if len(snippets) >= dbmodel.RedactEventMaxSnippets {
			continue
		}
		snippet := dbmodel.RedactSnippet{
			Detector: detector,
			Before:   redactAuditClip(pair.Raw, dbmodel.RedactSnippetValueMax),
			After:    redactAuditClip(pair.Token, dbmodel.RedactSnippetValueMax),
			Context:  redactAuditContextWindow(outbound, pair.Token, dbmodel.RedactSnippetContextMax),
		}
		// Positive evidence only: "the raw value is still visible in a field this
		// attempt sends upstream". Absence is not proven here, so the field stays
		// omitted (nil) rather than claiming false.
		if outbound != "" && strings.Contains(outbound, pair.Raw) {
			rawInUpstream := true
			snippet.RawInUpstream = &rawInUpstream
		}
		snippets = append(snippets, snippet)
	}
	detectors := make([]string, 0, len(seen))
	for _, letter := range dbmodel.RedactFlagLetters {
		if seen[string(letter)] {
			detectors = append(detectors, string(letter))
		}
	}
	return snippets, detectors
}

// redactAuditClip caps s at limit runes, marking the cut with "…".
func redactAuditClip(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

// redactAuditContextWindow returns the ≤max-rune window of text centred on token,
// or "" when the placeholder is not present.
func redactAuditContextWindow(text, token string, max int) string {
	if text == "" || token == "" || max <= 0 {
		return ""
	}
	index := strings.Index(text, token)
	if index < 0 {
		return ""
	}
	runes := []rune(text)
	start := utf8.RuneCountInString(text[:index])
	start += utf8.RuneCountInString(token) / 2
	start -= max / 2
	if start < 0 {
		start = 0
	}
	end := start + max
	if end > len(runes) {
		end = len(runes)
		start = end - max
		if start < 0 {
			start = 0
		}
	}
	return string(runes[start:end])
}
