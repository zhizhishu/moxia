package model

// Table tests for the redact_custom_rules storage contract: the JSON shape, the
// per-entry bounds, and the JS/RE2 common-subset pattern validator. Every case
// from the lane spec's rejection/acceptance list is pinned here, because the
// pattern validator is the only thing standing between an admin paste and a JS
// `new RegExp` that either throws per request or detects something else.

import (
	"strings"
	"testing"
)

func TestParseRedactCustomRulesRejects(t *testing.T) {
	tooManyWords := make([]string, 0, RedactCustomMaxManualWords+1)
	for i := 0; i <= RedactCustomMaxManualWords; i++ {
		tooManyWords = append(tooManyWords, "word-"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+(i/26)%26)))
	}
	tooManyRules := make([]string, 0, RedactCustomMaxRegexRules+1)
	for i := 0; i <= RedactCustomMaxRegexRules; i++ {
		tooManyRules = append(tooManyRules, `{"id":"rule-`+string(rune('a'+i%26))+string(rune('a'+(i/26)%26))+`","pattern":"ACME-[0-9]{4,}","enabled":true}`)
	}

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "manual word of one rune",
			raw:  `{"manual_words":["x"]}`,
			want: "must be 2..256",
		},
		{
			name: "manual word with leading and trailing space",
			raw:  `{"manual_words":[" acme-internal "]}`,
			want: "must not start or end with whitespace",
		},
		{
			name: "manual word that is only whitespace",
			raw:  `{"manual_words":["   "]}`,
			want: "must not start or end with whitespace",
		},
		{
			name: "manual word containing the placeholder prefix",
			raw:  `{"manual_words":["acme-{{Redact:host"]}`,
			want: "must not contain the placeholder prefix",
		},
		{
			name: "duplicate manual word",
			raw:  `{"manual_words":["acme-internal","acme-internal"]}`,
			want: "listed more than once",
		},
		{
			name: "too many manual words",
			raw:  `{"manual_words":["` + strings.Join(tooManyWords, `","`) + `"]}`,
			want: "above the limit of 200",
		},
		{
			name: "too many regex rules",
			raw:  `{"regex_rules":[` + strings.Join(tooManyRules, ",") + `]}`,
			want: "above the limit of 50",
		},
		{
			name: "bad rule id",
			raw:  `{"regex_rules":[{"id":"acme id","pattern":"ACME-[0-9]{4,}","enabled":true}]}`,
			want: "must be 1..64 characters",
		},
		{
			name: "empty rule id",
			raw:  `{"regex_rules":[{"id":"","pattern":"ACME-[0-9]{4,}","enabled":true}]}`,
			want: "must be 1..64 characters",
		},
		{
			name: "duplicate rule id",
			raw: `{"regex_rules":[{"id":"acme","pattern":"ACME-[0-9]{4,}","enabled":true},` +
				`{"id":"acme","pattern":"ACME-[0-9]{5,}","enabled":false}]}`,
			want: "used more than once",
		},
		{
			name: "rule name too long",
			raw:  `{"regex_rules":[{"id":"acme","name":"` + strings.Repeat("n", RedactCustomMaxNameRunes+1) + `","pattern":"ACME-[0-9]{4,}","enabled":true}]}`,
			want: "above the limit of 64",
		},
		{
			name: "unknown top-level key",
			raw:  `{"manual_words":["acme-internal"],"manual_word":["typo"]}`,
			want: "unknown field",
		},
		{
			name: "trailing data after the object",
			raw:  `{"manual_words":["acme-internal"]}{"manual_words":[]}`,
			want: "exactly one object",
		},
		{
			name: "not a JSON object",
			raw:  `["acme-internal"]`,
			want: "must be a JSON object",
		},
		{
			name: "oversized raw value",
			raw:  `{"manual_words":["` + strings.Repeat("a", RedactCustomRulesMaxRawBytes) + `"]}`,
			want: "above the limit of 65536 bytes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRedactCustomRules(tc.raw)
			if err == nil {
				t.Fatalf("ParseRedactCustomRules accepted %s, got %+v", tc.name, got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.want)
			}
		})
	}
}

func TestValidateRedactCustomPatternRejects(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		want    string
	}{
		{name: "star alone can match nothing", pattern: `a*`, want: "at least 3 are required"},
		{name: "short literal", pattern: `ab`, want: "at least 3 are required"},
		{name: "single class escape", pattern: `\d`, want: "at least 3 are required"},
		{name: "empty pattern", pattern: ``, want: "must not be empty"},
		{name: "nested plus", pattern: `(a+)+`, want: "nests repetition"},
		{name: "nested star", pattern: `(.*)*`, want: "nests repetition"},
		{name: "nested greedy group", pattern: `(?:\w+\s?)+`, want: "nests repetition"},
		{name: "inline flag", pattern: `(?i)abc`, want: "group modifier"},
		{name: "named group", pattern: `(?P<n>abc)`, want: "group modifier"},
		{name: "lookahead", pattern: `(?=abc)abc`, want: "group modifier"},
		{name: "RE2 anchor escape", pattern: `\Aabc`, want: `escape \A`},
		{name: "POSIX class", pattern: `[[:alpha:]]{3}`, want: "POSIX character class"},
		{name: "unicode class", pattern: `\p{Han}{3}`, want: `escape \p`},
		{name: "backreference", pattern: `(abc)\1`, want: "backreference"},
		{name: "oversized pattern", pattern: strings.Repeat("a", RedactCustomMaxPatternBytes+1), want: "above the limit of 512 bytes"},
		{name: "invalid UTF-8", pattern: "ACME-\xff\xfe", want: "not valid UTF-8"},
		{name: "NUL byte", pattern: "ACME-\x00-[0-9]{3}", want: "must not contain NUL"},
		{name: "unterminated class", pattern: `[A-Z{3}`, want: "unterminated character class"},
		{name: "trailing backslash", pattern: `ACME-\`, want: "lone backslash"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRedactCustomPattern(tc.pattern)
			if err == nil {
				t.Fatalf("ValidateRedactCustomPattern accepted %q", tc.pattern)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.want)
			}
		})
	}
}

func TestValidateRedactCustomPatternAccepts(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
	}{
		{name: "employee id", pattern: `[A-Z]{2}\d{6}`},
		{name: "acme sku", pattern: `ACME-[0-9]{4,}`},
		{name: "non-capturing group", pattern: `(?:acme|ACE)-[0-9]{3,}`},
		{name: "class with underscore and dash", pattern: `[A-Za-z_-]{3,}-[0-9]{2}`},
		{name: "escaped metacharacters", pattern: `ACME\.[0-9]{3}`},
		{name: "case-insensitive via class", pattern: `[Aa][Cc][Mm][Ee]-[0-9]{4}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRedactCustomPattern(tc.pattern); err != nil {
				t.Fatalf("ValidateRedactCustomPattern(%q) rejected: %v", tc.pattern, err)
			}
		})
	}
}

func TestParseRedactCustomRulesAccepts(t *testing.T) {
	for _, raw := range []string{"", "   \n\t ", "{}", `{"manual_words":[],"regex_rules":[]}`} {
		got, err := ParseRedactCustomRules(raw)
		if err != nil {
			t.Fatalf("ParseRedactCustomRules(%q) rejected: %v", raw, err)
		}
		if len(got.ManualWords) != 0 || len(got.RegexRules) != 0 {
			t.Fatalf("ParseRedactCustomRules(%q) = %+v, want empty", raw, got)
		}
	}
	if words := (RedactCustomRules{}).EnabledRegexRules(); words == nil || len(words) != 0 {
		t.Fatalf("EnabledRegexRules on the zero value must be an empty non-nil slice, got %#v", words)
	}

	const realistic = `{"manual_words":["acme-internal-host","Acme Falcon"],` +
		`"regex_rules":[` +
		`{"id":"employee-id","name":"Employee ID","pattern":"[A-Z]{2}\\d{6}","enabled":true},` +
		`{"id":"acme-sku","name":"","pattern":"ACME-[0-9]{4,}","enabled":false}]}`
	got, err := ParseRedactCustomRules(realistic)
	if err != nil {
		t.Fatalf("realistic config rejected: %v", err)
	}
	if len(got.ManualWords) != 2 || got.ManualWords[0] != "acme-internal-host" || got.ManualWords[1] != "Acme Falcon" {
		t.Fatalf("manual_words = %#v", got.ManualWords)
	}
	enabled := got.EnabledRegexRules()
	if len(enabled) != 1 || enabled[0].ID != "employee-id" || enabled[0].Pattern != `[A-Z]{2}\d{6}` {
		t.Fatalf("enabled rules = %#v, want only employee-id", enabled)
	}
	if len(got.RegexRules) != 2 {
		t.Fatalf("a disabled rule must stay in the stored config, got %#v", got.RegexRules)
	}
}

// TestValidateRedactCustomPatternRuneBudget pins that the minimum match length is
// counted in RUNES: a three-CJK-rune literal prefix passes, a two-rune one does
// not (one CJK rune is three UTF-8 bytes, so a byte-counting minimum would let a
// two-rune pattern through).
func TestValidateRedactCustomPatternRuneBudget(t *testing.T) {
	if err := ValidateRedactCustomPattern(`学号[0-9]{4}`); err != nil {
		t.Fatalf("three-rune literal prefix rejected: %v", err)
	}
	if err := ValidateRedactCustomPattern(`学号`); err == nil {
		t.Fatalf(`a two-rune literal ("学号" = 2 runes, 6 bytes) must be rejected`)
	}
	if err := ValidateRedactCustomPattern(`学`); err == nil {
		t.Fatalf("a one-rune literal pattern must be rejected")
	}
}
