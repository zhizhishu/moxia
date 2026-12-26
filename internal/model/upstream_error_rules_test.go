package model

import (
	"strings"
	"testing"
)

func TestUpstreamErrorRuleSettings(t *testing.T) {
	for _, raw := range []string{
		"", "[]", `[{"status":429,"response_status":503,"message":"Try later."}]`,
		`[{"keyword":" Busy ","response_status":429,"redacted":true}]`,
	} {
		if err := (&Setting{Key: SettingKeyUpstreamErrorRules, Value: raw}).Validate(); err != nil {
			t.Fatalf("valid rule rejected: %v", err)
		}
	}
	for _, raw := range []string{
		"null", "{}", "[] []", " ", `[{}]`, `[{"response_status":503,"message":"none"}]`,
		`[{"status":201,"response_status":503,"redacted":true}]`,
		`[{"status":429,"response_status":200,"message":"ok"}]`,
		`[{"status":429,"response_status":503,"message":"x","redacted":true}]`,
		`[{"status":429,"response_status":503,"passthrough_body":true}]`,
		`[{"keyword":" ","response_status":503,"redacted":true}]`,
		`[{"status":500,"response_status":502,"message":"two\nlines"}]`,
		strings.Repeat(" ", 16385), "[" + strings.Repeat("{},", 32) + "{}]",
	} {
		if err := (&Setting{Key: SettingKeyUpstreamErrorRules, Value: raw}).Validate(); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}
