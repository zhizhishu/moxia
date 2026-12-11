package relay

// Redaction audit capture helpers: the outbound-text projection used to locate a
// placeholder's context window, rune clipping, and the conservative detector
// classification. Split out of redact_audit_hook.go to stay under the per-file
// size cap; same package, same behaviour.

import (
	"regexp"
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
func redactAuditSnippetsFromPairs(pairs []redact.AuditPair, flags, outbound string) ([]dbmodel.RedactSnippet, []string) {
	snippets := make([]dbmodel.RedactSnippet, 0, dbmodel.RedactEventMaxSnippets)
	seen := make(map[string]bool, len(dbmodel.RedactFlagLetters))
	for _, pair := range pairs {
		detector := redactAuditDetector(pair.Raw, flags)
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

// Detector classification. The core's placeholder {{Redact:<sha256>}} carries no
// detector class (worker-core.js tokenFor hashes the raw value only), so the
// letters are recovered conservatively from the matched raw span, in the same
// priority order the core uses when it picks overlapping spans
// (gitleaks > secret > identity > email > phone > bank > entropy).

var (
	redactAuditSecretPattern      = regexp.MustCompile(`^sk-[A-Za-z0-9]{60,}$`)
	redactAuditEmailPattern       = regexp.MustCompile("^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$")
	redactAuditIdentityPattern    = regexp.MustCompile(`^[0-9]{17}[0-9Xx]$`)
	redactAuditPhoneCNPattern     = regexp.MustCompile(`^1[3-9][0-9]{9}$`)
	redactAuditPhoneIntlPattern   = regexp.MustCompile(`^\+([0-9][ .()\-]?){7,14}[0-9]$`)
	redactAuditBankPattern        = regexp.MustCompile(`^[0-9]{13,19}$`)
	redactAuditBankGroupedPattern = regexp.MustCompile(`^[0-9]{4}(?:[ -][0-9]{4}){2,3}(?:[ -][0-9]{1,3})?$`)
	redactAuditHighEntropyPattern = regexp.MustCompile(`^[A-Za-z0-9]{16,}$`)
	redactAuditGitleakPrefixes    = []string{
		"AKIA", "ASIA", "AGPA", "AIDA", "AROA", "AIPA", "ANPA",
		"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"xoxb-", "xoxp-", "xoxa-", "xoxr-", "xoxs-",
		"sk_live_", "sk_test_", "AIza", "ya29.", "SG.", "glpat-", "npm_", "pypi-",
	}
)

// redactAuditDetector maps one raw value to its detector letter, honoring the
// enabled flag set (a detector that never ran cannot have produced the match).
func redactAuditDetector(raw, flags string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	flags = strings.ToUpper(strings.TrimSpace(flags))
	if flags == "" {
		flags = dbmodel.RedactFlagLetters
	}
	if len(flags) == 1 {
		if strings.ContainsRune(dbmodel.RedactFlagLetters, rune(flags[0])) {
			return flags
		}
		return ""
	}
	enabled := func(letter byte) bool { return strings.IndexByte(flags, letter) >= 0 }
	switch {
	case enabled('G') && redactAuditGitleakLike(raw):
		return "G"
	case enabled('S') && redactAuditSecretPattern.MatchString(raw):
		return "S"
	case enabled('I') && redactAuditIdentityPattern.MatchString(raw):
		return "I"
	case enabled('E') && redactAuditEmailPattern.MatchString(raw):
		return "E"
	case enabled('P') && (redactAuditPhoneCNPattern.MatchString(raw) || redactAuditPhoneIntlPattern.MatchString(raw)):
		return "P"
	case enabled('B') && (redactAuditBankPattern.MatchString(raw) || redactAuditBankGroupedPattern.MatchString(raw)):
		return "B"
	case enabled('H') && redactAuditHighEntropyPattern.MatchString(raw):
		return "H"
	}
	return ""
}

// redactAuditGitleakLike recognizes the well-known credential prefixes the core's
// gitleaks rule set matches. Anything more exotic stays unclassified (""), which
// is the documented outcome for "cannot tell which detector fired".
func redactAuditGitleakLike(raw string) bool {
	for _, prefix := range redactAuditGitleakPrefixes {
		if strings.HasPrefix(raw, prefix) && len(raw) >= len(prefix)+10 {
			return true
		}
	}
	return strings.HasPrefix(raw, "eyJ") && strings.Count(raw, ".") == 2 && len(raw) >= 40
}
