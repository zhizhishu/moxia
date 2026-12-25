package authropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

const (
	legacyMessagesContractVersion = "2023-06-01"
	strictMessagesContractVersion = "2026-10-21"
)

// messagesContract is the resolved Anthropic Messages request contract.
// Version is the caller-authorized wire version (never downgraded). Under the
// 2026-10-21 contract any forbidden sampling field present on the wire —
// including a value equal to the model default — is a local 400, never silently
// deleted and never rewritten to an older version.
type messagesContract struct {
	Version         string
	StrictSampling  bool
	Model           string
	ForbiddenFields []string
}

var messagesSamplingFields = []string{"temperature", "top_p", "top_k"}

func resolveMessagesContract(req *model.InternalLLMRequest) messagesContract {
	version := legacyMessagesContractVersion
	modelName := ""
	if req != nil {
		modelName = req.Model
		if v := strings.TrimSpace(req.TransformOptions.AnthropicVersion); v != "" {
			version = v
		} else if v := rawAnthropicVersion(req.RawRequest); v != "" {
			version = v
		}
	}
	strict := messagesVersionAtLeast(version, strictMessagesContractVersion)
	contract := messagesContract{
		Version:        version,
		StrictSampling: strict,
		Model:          modelName,
	}
	if strict {
		contract.ForbiddenFields = append([]string(nil), messagesSamplingFields...)
	}
	return contract
}

// validateMessagesContract rejects forbidden sampling fields before any body
// shaping or network dispatch. Presence is checked on the raw client body when
// available so an explicit null/default value still counts as present.
func validateMessagesContract(req *model.InternalLLMRequest, contract messagesContract) error {
	if req == nil || !contract.StrictSampling {
		return nil
	}
	present := messagesSamplingFieldsPresent(req)
	if len(present) == 0 {
		return nil
	}
	return &model.ClientRequestError{
		StatusCode: 400,
		Type:       "invalid_request_error",
		Code:       "unsupported_sampling_parameter",
		Message: fmt.Sprintf("sampling fields %s are not allowed under Anthropic API version %s",
			strings.Join(present, ", "), contract.Version),
	}
}

func messagesSamplingFieldsPresent(req *model.InternalLLMRequest) []string {
	if req == nil {
		return nil
	}
	seen := make(map[string]bool)
	if req.RawAPIFormat == model.APIFormatAnthropicMessage && len(req.RawRequest) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(req.RawRequest, &raw); err == nil {
			for _, field := range samplingFieldsPresentInMap(raw) {
				seen[field] = true
			}
		}
	}
	if req.Temperature != nil {
		seen["temperature"] = true
	}
	if req.TopP != nil {
		seen["top_p"] = true
	}
	if req.TopK != nil {
		seen["top_k"] = true
	}
	present := make([]string, 0, len(seen))
	for _, field := range messagesSamplingFields {
		if seen[field] {
			present = append(present, field)
		}
	}
	return present
}

func samplingFieldsPresentInMap(raw map[string]json.RawMessage) []string {
	present := make([]string, 0, len(messagesSamplingFields))
	for _, field := range messagesSamplingFields {
		if _, ok := raw[field]; ok {
			present = append(present, field)
		}
	}
	return present
}

// ValidateFinalMessagesWireRequest validates the final outgoing Anthropic wire
// request after channel ParamOverride and CustomHeader have been applied. The
// adapter-level check covers the inbound contract; this second gate catches an
// operator override that reintroduces a forbidden sampling field or upgrades
// the effective Anthropic-Version header into the strict contract.
func ValidateFinalMessagesWireRequest(req *http.Request) error {
	if req == nil {
		return nil
	}
	version := strings.TrimSpace(req.Header.Get("Anthropic-Version"))
	if !messagesVersionAtLeast(version, strictMessagesContractVersion) {
		return nil
	}
	if req.Body == nil {
		return nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return fmt.Errorf("failed to read final anthropic request body: %w", err)
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.ContentLength = int64(len(body))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	present := samplingFieldsPresentInMap(raw)
	if len(present) == 0 {
		return nil
	}
	return &model.ClientRequestError{
		StatusCode: 400,
		Type:       "invalid_request_error",
		Code:       "unsupported_sampling_parameter",
		Message: fmt.Sprintf("sampling fields %s are not allowed under Anthropic API version %s",
			strings.Join(present, ", "), version),
	}
}

func rawAnthropicVersion(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var payload struct {
		AnthropicVersion string `json:"anthropic_version"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.AnthropicVersion)
}

func messagesVersionAtLeast(version, floor string) bool {
	v, ok := parseMessagesVersion(version)
	if !ok {
		return false
	}
	f, ok := parseMessagesVersion(floor)
	if !ok {
		return false
	}
	for i := range v {
		if v[i] != f[i] {
			return v[i] > f[i]
		}
	}
	return true
}

func parseMessagesVersion(version string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimSpace(version), "-")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		if part == "" {
			return out, false
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
