package relay

// Lane 1 redaction additions that the call sites in redact.go reach through two
// one-line hooks:
//
//  1. newRedactSession — the per-attempt session plus the admin custom rules
//     (manual words / regex patterns, the `M` detector). A failed load or a JS
//     compile failure rejects the attempt (fail-closed) instead of scanning with
//     a partial rule set.
//  2. redactMessagesUnsignedReasoning — redactMessagesText plus the UNSIGNED part
//     of a chat history assistant message's reasoning text. Signed model state
//     (reasoning_signature / encrypted / redacted thinking) stays byte-identical,
//     exactly as before.
//
// Nothing here touches headers, fingerprints, connection setup or the outbound
// shape: only application body text is rewritten.

import (
	"fmt"
	"strings"
	"sync"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/redact"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// RedactCustomRulesConfigError marks a stored redact_custom_rules value that the
// parser rejected. It is the one custom-rules failure an operator can fix by
// editing the setting, so the admin test endpoint answers it with 400 instead of
// 500 (server/handlers/redact.go). A JS compile failure is NOT this type: that
// means the pattern escaped validation and is reported as a server-side fault.
type RedactCustomRulesConfigError struct {
	Err error
}

func (e *RedactCustomRulesConfigError) Error() string {
	return fmt.Sprintf("redact: custom rules setting %s is invalid: %v", dbmodel.SettingKeyRedactCustomRules, e.Err)
}

func (e *RedactCustomRulesConfigError) Unwrap() error { return e.Err }

// redactCustomRulesCache holds the parsed custom rules of the last raw value the
// loader saw. One entry is enough: the setting is read on every redacting
// attempt, changes only when an admin saves it, and parsing is a full JSON +
// regex validation — re-doing that per request would be a per-request cost for a
// value that almost never changes. Failures are never cached, so a fixed setting
// takes effect immediately.
var (
	redactCustomRulesMu     sync.Mutex
	redactCustomRulesRaw    string
	redactCustomRulesValue  dbmodel.RedactCustomRules
	redactCustomRulesLoaded bool
)

// loadRedactCustomRules reads and validates the admin custom rules setting.
// A settings read error or a blank value means "no admin rules" — the built-in
// detectors are unaffected by it, and failing closed here would disable the M
// detector for the whole instance because its configuration is missing.
func loadRedactCustomRules() (dbmodel.RedactCustomRules, error) {
	raw, err := op.SettingGetString(dbmodel.SettingKeyRedactCustomRules)
	if err != nil || strings.TrimSpace(raw) == "" {
		return dbmodel.RedactCustomRules{}, nil
	}
	redactCustomRulesMu.Lock()
	defer redactCustomRulesMu.Unlock()
	if redactCustomRulesLoaded && redactCustomRulesRaw == raw {
		return redactCustomRulesValue, nil
	}
	parsed, parseErr := dbmodel.ParseRedactCustomRules(raw)
	if parseErr != nil {
		return dbmodel.RedactCustomRules{}, &RedactCustomRulesConfigError{Err: parseErr}
	}
	redactCustomRulesRaw = raw
	redactCustomRulesValue = parsed
	redactCustomRulesLoaded = true
	return parsed, nil
}

// redactFlagsEnableManual reports whether a detector flag string turns the M
// (manual) detector on, mirroring the core's parseFlags: an EMPTY string means
// "all detectors" (so M included), otherwise the letter has to be present. An
// old stored "HPSIBEG" therefore keeps M off, which is the intended upgrade
// behaviour.
func redactFlagsEnableManual(flags string) bool {
	trimmed := strings.TrimSpace(flags)
	if trimmed == "" {
		return true
	}
	return strings.ContainsRune(strings.ToUpper(trimmed), 'M')
}

// ApplyRedactCustomRules installs the admin manual words and enabled regex rules
// on one session. It returns nil without reading the setting when the flags do
// not enable M, and without touching the session when there is nothing
// configured. A parse/compile failure is returned so the caller can fail closed.
// Exported because the admin redact-test endpoint reuses it with the flags the
// operator typed into the sample box.
func ApplyRedactCustomRules(s *redact.Session, flags string) error {
	if s == nil || !redactFlagsEnableManual(flags) {
		return nil
	}
	rules, err := loadRedactCustomRules()
	if err != nil {
		return err
	}
	enabled := rules.EnabledRegexRules()
	if len(rules.ManualWords) == 0 && len(enabled) == 0 {
		return nil
	}
	compiled := make([]redact.CustomRegexRule, 0, len(enabled))
	for _, rule := range enabled {
		compiled = append(compiled, redact.CustomRegexRule{ID: rule.ID, Pattern: rule.Pattern})
	}
	return s.ApplyCustomRules(rules.ManualWords, compiled)
}

// newRedactSession creates the attempt's session (flags, inbound protocol, notice)
// and installs the admin custom rules on it. The session is closed when the rules
// cannot be installed: the caller turns the error into a fail-closed rejection, so
// no VM may leak back into the pool on that path.
func newRedactSession(engine *redact.Engine, flags, protocol string, notice bool) (*redact.Session, error) {
	s, err := engine.NewSession(flags, protocol, notice)
	if err != nil {
		return nil, err
	}
	if err := ApplyRedactCustomRules(s, flags); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// redactReasoningSigned reports whether an assistant history message carries
// SIGNED model state, in which case its reasoning text is replayed verbatim.
//
// At the internal-model level the only signed carrier is ReasoningSignature: the
// three inbound transformers store every opaque provider blob there — a bare
// DeepSeek/Anthropic thinking signature, an OpenAI encrypted_content, and an
// Anthropic redacted_thinking payload (recognisable by its "redacted_thinking:"
// prefix). A non-empty value therefore means "the upstream signed this text":
// rewriting it would invalidate the signature and the upstream would reject or
// mis-attribute the turn.
func redactReasoningSigned(msg model.Message) bool {
	return msg.ReasoningSignature != nil && *msg.ReasoningSignature != ""
}

// hasUnsignedReasoning reports whether any assistant message carries non-empty
// unsigned reasoning text so the zero-hit fast path in applyInboundRedactionCore
// never skips the per-field reasoning pass on protocol conversions.
func hasUnsignedReasoning(msgs []model.Message) bool {
	for _, msg := range msgs {
		if !strings.EqualFold(msg.Role, "assistant") || redactReasoningSigned(msg) {
			continue
		}
		if (msg.ReasoningContent != nil && *msg.ReasoningContent != "") || (msg.Reasoning != nil && *msg.Reasoning != "") {
			return true
		}
	}
	return false
}

// redactMessagesUnsignedReasoning is redactMessagesText plus the unsigned half of
// the chat reasoning fields. OpenAI-chat history can carry an assistant turn's
// reasoning text in `reasoning_content` / `reasoning`, and until now the
// per-field pass never looked at either, so a credential quoted inside reasoning
// reached the upstream raw.
//
// The policy is "signed stays byte-identical, unsigned is scanned like content":
// a message with a non-empty signature (any provider, including encrypted and
// redacted_thinking payloads) is skipped exactly as before. Everything else goes
// through RedactText, which mints placeholders restorable from this same session,
// so the client gets the original text back wherever the model echoes a
// placeholder (non-stream body restore / stream event restore both walk every
// string value).
//
// redactMessagesText already returns a deep copy; the redacted reasoning value is
// stored in a NEW *string so the caller's messages, their pointers and their
// slices are never mutated.
func redactMessagesUnsignedReasoning(s *redact.Session, msgs []model.Message) ([]model.Message, error) {
	out, err := redactMessagesText(s, msgs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if !strings.EqualFold(out[i].Role, "assistant") || redactReasoningSigned(out[i]) {
			continue
		}
		// An empty value is left pointer-identical: it carries no text to scan and the
		// wire shape must not change for a message that simply has no reasoning.
		if out[i].ReasoningContent != nil && *out[i].ReasoningContent != "" {
			redacted, rerr := s.RedactText(*out[i].ReasoningContent)
			if rerr != nil {
				return nil, fmt.Errorf("redact: reasoning_content redaction failed: %w", rerr)
			}
			out[i].ReasoningContent = &redacted
		}
		if out[i].Reasoning != nil && *out[i].Reasoning != "" {
			redacted, rerr := s.RedactText(*out[i].Reasoning)
			if rerr != nil {
				return nil, fmt.Errorf("redact: reasoning redaction failed: %w", rerr)
			}
			out[i].Reasoning = &redacted
		}
	}
	return out, nil
}
