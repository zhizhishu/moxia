package redact

// Admin custom rules on the session: manual words plus admin regex patterns, the
// `M` ("manual") detector. apply goes through the core's own
// __cosy.configureCustomRules, which compiles each pattern with
// `new RegExp(pattern, "g")` and stores the lists on the session's
// RedactionContext. Every later RedactText / RedactJSONBody / RedactJSONText call
// on this session therefore sees them.
//
// The lists are validated (shape, bounds, JS/RE2 common subset) by
// model.ParseRedactCustomRules before they get here; this file does not re-check
// them — it only builds real JS arrays (never Go slices) and surfaces a JS
// failure as an error, so a bad pattern can never silently degrade to
// "no custom rules".

import (
	"encoding/json"
	"fmt"

	"github.com/dop251/goja"
)

// CustomRegexRule is one admin regex rule that the caller already validated
// (model.ParseRedactCustomRules).
type CustomRegexRule struct {
	ID      string `json:"id"`
	Pattern string `json:"pattern"`
}

// ApplyCustomRules installs manual words + regex rules on the session's
// RedactionContext through __cosy.configureCustomRules. Effective only when the
// session flags enable M (the core checks the flag itself; the relay's loader is
// the gate that skips this call entirely). Call before any Redact* call.
//
// The payload is marshaled to JSON and re-parsed inside the VM so the JS side
// receives real Arrays (a Go slice exported by goja would be a proxy object the
// core's `Array.isArray`/`new Set(...)` checks do not accept). nil slices become
// empty arrays.
func (s *Session) ApplyCustomRules(manualWords []string, rules []CustomRegexRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vm == nil {
		return fmt.Errorf("redact: session closed")
	}
	payload := struct {
		ManualWords []string          `json:"manual_words"`
		RegexRules  []CustomRegexRule `json:"regex_rules"`
	}{ManualWords: manualWords, RegexRules: rules}
	if payload.ManualWords == nil {
		payload.ManualWords = []string{}
	}
	if payload.RegexRules == nil {
		payload.RegexRules = []CustomRegexRule{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("redact: configureCustomRules: %w", err)
	}
	parsed, err := s.parseJSON(raw)
	if err != nil {
		return fmt.Errorf("redact: configureCustomRules: %w", err)
	}
	configure, err := s.fn("configureCustomRules")
	if err != nil {
		return err
	}
	obj := parsed.ToObject(s.vm)
	// A JS throw (an invalid pattern reaching `new RegExp`) propagates: the caller
	// treats it as a hard failure rather than scanning with partial rules.
	if _, err := configure(goja.Undefined(), s.ctx, obj.Get("manual_words"), obj.Get("regex_rules")); err != nil {
		return fmt.Errorf("redact: configureCustomRules: %w", err)
	}
	return nil
}
