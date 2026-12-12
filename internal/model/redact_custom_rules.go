package model

// Admin custom redaction rules: the manual words and custom regex patterns that
// the `M` ("manual") detector applies on top of the built-in detectors. They are
// stored as ONE JSON setting (redact_custom_rules) and reach the JS core through
// __cosy.configureCustomRules before any scan.
//
// This file owns the storage contract only: shape, bounds and the JS/RE2 common
// syntax subset a pattern must stay inside. The relay loader parses the stored
// value through ParseRedactCustomRules and the engine compiles the accepted
// patterns with `new RegExp(pattern, "g")`, so a pattern that passes here must
// compile the same way in both engines — that is what the checks below buy.

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

const (
	// RedactCustomRulesMaxRawBytes bounds the stored JSON itself. The per-entry
	// limits below are the real contract; this coarse guard keeps a hostile or
	// accidentally pasted blob out of the settings table and out of the per-request
	// loader (which parses the raw value once and caches it by string).
	RedactCustomRulesMaxRawBytes = 64 << 10
	// RedactCustomMaxManualWords / RedactCustomMaxRegexRules bound the lists: one
	// scan walks every word and every rule over every text value, so the count is a
	// per-request cost multiplier.
	RedactCustomMaxManualWords = 200
	RedactCustomMaxRegexRules  = 50
	// RedactCustomMinWordRunes keeps one word from matching half of the text: a
	// single character would replace every occurrence of it.
	RedactCustomMinWordRunes = 2
	RedactCustomMaxWordRunes = 256
	RedactCustomMaxNameRunes = 64
	// RedactCustomMaxPatternBytes bounds one pattern; RedactCustomMinPatternRunes is
	// the shortest match a pattern may be able to produce.
	RedactCustomMaxPatternBytes = 512
	RedactCustomMinPatternRunes = 3
	// redactCustomTokenPrefix is the placeholder prefix the core mints. A manual
	// word containing it could be restored into a forged placeholder, so it is
	// rejected outright.
	redactCustomTokenPrefix = "{{Redact:"
)

// redactCustomRuleIDPattern is the rule-id alphabet. The id ends up in the JS
// rule object and in audit metadata, so it stays to characters that need no
// escaping anywhere downstream.
var redactCustomRuleIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RedactCustomRegexRule is one admin regex rule. Enabled is the per-rule switch;
// a disabled rule is kept in the stored config but never reaches the engine.
type RedactCustomRegexRule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Enabled bool   `json:"enabled"`
}

// RedactCustomRules is the decoded redact_custom_rules setting.
type RedactCustomRules struct {
	ManualWords []string                `json:"manual_words"`
	RegexRules  []RedactCustomRegexRule `json:"regex_rules"`
}

// EnabledRegexRules returns the rules the engine should compile, in stored order.
// The result is always non-nil so callers can range over it unconditionally.
func (r RedactCustomRules) EnabledRegexRules() []RedactCustomRegexRule {
	out := make([]RedactCustomRegexRule, 0, len(r.RegexRules))
	for _, rule := range r.RegexRules {
		if rule.Enabled {
			out = append(out, rule)
		}
	}
	return out
}

// ParseRedactCustomRules decodes and validates the stored redact_custom_rules
// value. "" / whitespace is the unconfigured state and returns a zero value with
// no error. The FIRST violation is returned; unknown top-level keys and trailing
// data are rejected so a typo cannot silently drop half of the config.
func ParseRedactCustomRules(raw string) (RedactCustomRules, error) {
	var out RedactCustomRules
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out, nil
	}
	if len(raw) > RedactCustomRulesMaxRawBytes {
		return out, fmt.Errorf("custom rules JSON is %d bytes, above the limit of %d bytes", len(raw), RedactCustomRulesMaxRawBytes)
	}
	if trimmed[0] != '{' {
		return RedactCustomRules{}, fmt.Errorf("custom rules must be a JSON object with manual_words and regex_rules")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return RedactCustomRules{}, fmt.Errorf("custom rules must be a JSON object with manual_words and regex_rules: %w", err)
	}
	if err := dec.Decode(new(struct{})); err != io.EOF {
		return RedactCustomRules{}, fmt.Errorf("custom rules JSON must contain exactly one object")
	}
	if err := out.validate(); err != nil {
		return RedactCustomRules{}, err
	}
	return out, nil
}

func (r RedactCustomRules) validate() error {
	if len(r.ManualWords) > RedactCustomMaxManualWords {
		return fmt.Errorf("manual_words has %d entries, above the limit of %d", len(r.ManualWords), RedactCustomMaxManualWords)
	}
	seenWords := make(map[string]struct{}, len(r.ManualWords))
	for _, word := range r.ManualWords {
		if !utf8.ValidString(word) {
			return fmt.Errorf("manual word %q is not valid UTF-8", word)
		}
		if strings.TrimSpace(word) != word {
			return fmt.Errorf("manual word %q must not start or end with whitespace", word)
		}
		if n := utf8.RuneCountInString(word); n < RedactCustomMinWordRunes || n > RedactCustomMaxWordRunes {
			return fmt.Errorf("manual word %q is %d characters long, must be %d..%d", word, n, RedactCustomMinWordRunes, RedactCustomMaxWordRunes)
		}
		if strings.Contains(word, redactCustomTokenPrefix) {
			return fmt.Errorf("manual word %q must not contain the placeholder prefix %q", word, redactCustomTokenPrefix)
		}
		if _, dup := seenWords[word]; dup {
			return fmt.Errorf("manual word %q is listed more than once", word)
		}
		seenWords[word] = struct{}{}
	}
	if len(r.RegexRules) > RedactCustomMaxRegexRules {
		return fmt.Errorf("regex_rules has %d entries, above the limit of %d", len(r.RegexRules), RedactCustomMaxRegexRules)
	}
	seenIDs := make(map[string]struct{}, len(r.RegexRules))
	for _, rule := range r.RegexRules {
		if !redactCustomRuleIDPattern.MatchString(rule.ID) {
			return fmt.Errorf("regex rule id %q must be 1..64 characters of A-Z a-z 0-9 _ -", rule.ID)
		}
		if _, dup := seenIDs[rule.ID]; dup {
			return fmt.Errorf("regex rule id %q is used more than once", rule.ID)
		}
		seenIDs[rule.ID] = struct{}{}
		if n := utf8.RuneCountInString(rule.Name); n > RedactCustomMaxNameRunes {
			return fmt.Errorf("regex rule %q name is %d characters long, above the limit of %d", rule.ID, n, RedactCustomMaxNameRunes)
		}
		if err := ValidateRedactCustomPattern(rule.Pattern); err != nil {
			return fmt.Errorf("regex rule %q: %w", rule.ID, err)
		}
	}
	return nil
}

// ValidateRedactCustomPattern accepts only patterns that mean the same thing in
// JavaScript and in Go's RE2. Both engines are involved: the core compiles the
// pattern with `new RegExp(p, "g")`, the relay's pre-flight checks use
// regexp/syntax. Anything outside the common subset is rejected instead of
// silently detecting differently on the two sides.
//
// Beyond syntax it enforces two cost/shape floors: the pattern must be able to
// match at least RedactCustomMinPatternRunes characters (a 1-2 character match
// replaces half the text) and may not nest repetition (star height <= 1), which
// is what makes a JS regex backtrack catastrophically on a long text value.
func ValidateRedactCustomPattern(pattern string) error {
	if pattern == "" {
		return fmt.Errorf("pattern must not be empty")
	}
	if len(pattern) > RedactCustomMaxPatternBytes {
		return fmt.Errorf("pattern is %d bytes, above the limit of %d bytes", len(pattern), RedactCustomMaxPatternBytes)
	}
	if !utf8.ValidString(pattern) {
		return fmt.Errorf("pattern is not valid UTF-8")
	}
	if strings.ContainsRune(pattern, 0) {
		return fmt.Errorf("pattern must not contain NUL")
	}
	if err := checkRedactCustomPatternSyntax(pattern); err != nil {
		return err
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return fmt.Errorf("pattern does not compile: %w", err)
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("pattern does not compile: %w", err)
	}
	// Star height is checked first: "(a+)+" would also fail the length floor, but
	// the actionable objection is the catastrophic backtracking.
	if h := redactCustomStarHeight(parsed); h > 1 {
		return fmt.Errorf("pattern nests repetition (star height %d, at most 1 is allowed)", h)
	}
	if n := redactCustomMinMatchRunes(parsed); n < RedactCustomMinPatternRunes {
		return fmt.Errorf("pattern can match as few as %d characters, at least %d are required", n, RedactCustomMinPatternRunes)
	}
	return nil
}

// checkRedactCustomPatternSyntax walks the pattern with a small lexer that skips
// escaped runes and character classes, rejecting the constructs the two engines
// spell differently:
//
//   - group modifiers `(?...)` except the non-capturing `(?:...)` — inline flags,
//     named groups and lookarounds exist only in JavaScript;
//   - the escapes \A \z \Z \Q \E \p \P \C, `\x{...}` and backreferences \1..\9 —
//     RE2 has no backreferences, JavaScript has no \A/\z/\Q/\E/\p/\C;
//   - POSIX classes `[[:alpha:]]`, which JavaScript reads as a literal "[[".
func checkRedactCustomPatternSyntax(pattern string) error {
	runes := []rune(pattern)
	inClass := false
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if c == '\\' {
			if i+1 >= len(runes) {
				return fmt.Errorf("pattern ends with a lone backslash")
			}
			next := runes[i+1]
			switch {
			case next >= '0' && next <= '9':
				return fmt.Errorf(`pattern uses the backreference \%c, which RE2 cannot express`, next)
			case strings.ContainsRune("AzZQEpPC", next):
				return fmt.Errorf(`pattern uses the escape \%c, which is not available in both JavaScript and RE2`, next)
			case next == 'x' && i+2 < len(runes) && runes[i+2] == '{':
				return fmt.Errorf(`pattern uses the code point escape \x{...}, which JavaScript does not support`)
			}
			i++ // skip the escaped rune so an escaped '[' or '(' is never read as syntax
			continue
		}
		if inClass {
			switch {
			case c == ']':
				inClass = false
			case c == '[' && i+1 < len(runes) && runes[i+1] == ':':
				return fmt.Errorf("pattern uses a POSIX character class, which is not available in both JavaScript and RE2")
			}
			continue
		}
		switch c {
		case '[':
			inClass = true
			// Both engines let a class start with '^' and treat a leading ']' as a
			// literal; skip those so the POSIX probe below sees the real class head.
			if i+1 < len(runes) && runes[i+1] == '^' {
				i++
			}
			if i+1 < len(runes) && runes[i+1] == ']' {
				i++
			}
			if i+2 < len(runes) && runes[i+1] == '[' && runes[i+2] == ':' {
				return fmt.Errorf("pattern uses a POSIX character class, which is not available in both JavaScript and RE2")
			}
		case '(':
			if i+1 < len(runes) && runes[i+1] == '?' && (i+2 >= len(runes) || runes[i+2] != ':') {
				return fmt.Errorf("pattern uses a group modifier (?...), only the non-capturing group (?:...) is allowed")
			}
		}
	}
	if inClass {
		return fmt.Errorf("pattern has an unterminated character class")
	}
	return nil
}

// redactCustomMinMatchRunes returns the smallest number of runes this expression
// can match: Star/Quest and every zero-width assertion contribute nothing,
// Repeat contributes Min repetitions of its body, and an alternation is only as
// long as its shortest branch.
func redactCustomMinMatchRunes(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 1
	case syntax.OpCapture:
		return redactCustomMinMatchRunes(re.Sub[0])
	case syntax.OpConcat:
		total := 0
		for _, sub := range re.Sub {
			total += redactCustomMinMatchRunes(sub)
		}
		return total
	case syntax.OpAlternate:
		min := -1
		for _, sub := range re.Sub {
			if n := redactCustomMinMatchRunes(sub); min < 0 || n < min {
				min = n
			}
		}
		if min < 0 {
			return 0
		}
		return min
	case syntax.OpPlus:
		return redactCustomMinMatchRunes(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * redactCustomMinMatchRunes(re.Sub[0])
	default:
		// Star, Quest and the empty-width assertions (anchors, word boundaries).
		return 0
	}
}

// redactCustomStarHeight counts the deepest nesting of repetition (Star, Plus,
// and Repeat with a bound other than exactly one). Height 1 is a flat quantifier;
// height 2 means a quantified group contains another quantifier, which is the
// shape that makes a backtracking engine retry exponentially often.
func redactCustomStarHeight(re *syntax.Regexp) int {
	nested := 0
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus:
		nested = 1
	case syntax.OpRepeat:
		if re.Max != 1 {
			nested = 1
		}
	}
	depth := 0
	for _, sub := range re.Sub {
		if h := redactCustomStarHeight(sub); h > depth {
			depth = h
		}
	}
	return nested + depth
}
