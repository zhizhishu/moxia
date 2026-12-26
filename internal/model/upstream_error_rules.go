package model

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"

	"github.com/zhizhishu/moxia/internal/utils/xredact"
)

const UpstreamErrorModeCustom = "custom_message"

// Keep the two effective values renderable by deployed settings pages. Old rows
// remain untouched so that rolling back does not destroy the operator's choices.
func EffectiveUpstreamErrorMode(value string) string {
	if strings.TrimSpace(value) == UpstreamErrorModeCustom {
		return UpstreamErrorModeCustom
	}
	return UpstreamErrorBodyModeUnified
}

type UpstreamErrorRule struct {
	Status         int    `json:"status,omitempty"`
	Keyword        string `json:"keyword,omitempty"`
	ResponseStatus int    `json:"response_status"`
	Message        string `json:"message,omitempty"`
	Redacted       bool   `json:"redacted,omitempty"`
}

// Empty storage is reserved for the legacy custom message. [] explicitly
// disables every rule. Invalid imports must not fall back to the legacy rule.
func ParseUpstreamErrorRules(raw string) ([]UpstreamErrorRule, error) {
	invalid := errors.New("invalid upstream error rules")
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 16*1024 {
		return nil, invalid
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var rules []UpstreamErrorRule
	if err := dec.Decode(&rules); err != nil || rules == nil || len(rules) > 32 {
		return nil, invalid
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	for i := range rules {
		r := &rules[i]
		if strings.IndexFunc(r.Keyword+r.Message, func(c rune) bool { return unicode.IsControl(c) || unicode.Is(unicode.Cf, c) }) >= 0 {
			return nil, invalid
		}
		for _, literal := range []string{r.Message, r.Keyword} {
			if xredact.Secrets(xredact.URLSecrets(literal)) != strings.TrimSpace(literal) {
				return nil, invalid
			}
		}
		r.Keyword = strings.ToLower(strings.TrimSpace(r.Keyword))
		r.Message = strings.TrimSpace(r.Message)
		if (r.Status == 0 && r.Keyword == "") || (r.Status != 0 && (r.Status < 400 || r.Status > 599)) ||
			r.ResponseStatus < 400 || r.ResponseStatus > 599 || len(r.Keyword) > 128 || len(r.Message) > 512 ||
			(r.Redacted == (r.Message != "")) {
			return nil, invalid
		}
	}
	return rules, nil
}
