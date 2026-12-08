package authropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

const defaultAnthropicInputSchemaJSON = `{"type":"object","properties":{}}`

// TestDefaultAnthropicInputSchema covers the C-P0-4 boundary: only an absent,
// empty/whitespace-only, or literal JSON null schema is replaced by Claude's
// minimal object schema. Real schemas (including a top-level union) and invalid
// schemas are passed through byte-for-byte, never silently normalized or
// swallowed.
func TestDefaultAnthropicInputSchema(t *testing.T) {
	const valid = `{"type":"object","properties":{"query":{"type":"string"}}}`
	const union = `{"oneOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"number"}}}]}`
	const formatted = " { \"type\" : \"object\",\n  \"properties\" : {} } "

	cases := []struct {
		name string
		in   json.RawMessage
		want string
	}{
		{"nil/absent", nil, defaultAnthropicInputSchemaJSON},
		{"empty", json.RawMessage(""), defaultAnthropicInputSchemaJSON},
		{"whitespace only", json.RawMessage(" \n\t "), defaultAnthropicInputSchemaJSON},
		{"literal null", json.RawMessage("null"), defaultAnthropicInputSchemaJSON},
		{"literal null with whitespace", json.RawMessage(" \n null \t"), defaultAnthropicInputSchemaJSON},
		{"valid object untouched", json.RawMessage(valid), valid},
		{"valid formatting untouched", json.RawMessage(formatted), formatted},
		{"empty object untouched", json.RawMessage(`{}`), `{}`},
		{"schema without type untouched", json.RawMessage(`{"properties":{}}`), `{"properties":{}}`},
		{"top-level union untouched", json.RawMessage(union), union},
		{"invalid JSON untouched", json.RawMessage(`{"type":`), `{"type":`},
		{"quoted empty string untouched", json.RawMessage(`""`), `""`},
		{"non-object untouched", json.RawMessage(`[]`), `[]`},
		{"invalid null keyword case untouched", json.RawMessage("NULL"), "NULL"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := defaultAnthropicInputSchema(tc.in)
			if string(got) != tc.want {
				t.Fatalf("defaultAnthropicInputSchema(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestConvertToolsDefaultsOnlyMissingInputSchema checks the actual outbound tool
// conversion, not just the helper: a function tool with no parameters gets the
// minimal object schema while valid, union, and invalid schemas keep their bytes.
func TestConvertToolsDefaultsOnlyMissingInputSchema(t *testing.T) {
	valid := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)
	union := json.RawMessage(`{"oneOf":[{"type":"object"}]}`)
	invalid := json.RawMessage(`{"type":`)

	tools := []model.Tool{
		{Type: "function", Function: model.Function{Name: "missing"}},
		{Type: "function", Function: model.Function{Name: "empty", Parameters: json.RawMessage("")}},
		{Type: "function", Function: model.Function{Name: "null", Parameters: json.RawMessage(" null ")}},
		{Type: "function", Function: model.Function{Name: "valid", Parameters: valid}},
		{Type: "function", Function: model.Function{Name: "union", Parameters: union}},
		{Type: "function", Function: model.Function{Name: "invalid", Parameters: invalid}},
	}

	converted := convertTools(tools)
	if len(converted) != len(tools) {
		t.Fatalf("convertTools returned %d tools, want %d", len(converted), len(tools))
	}
	wants := []string{
		defaultAnthropicInputSchemaJSON,
		defaultAnthropicInputSchemaJSON,
		defaultAnthropicInputSchemaJSON,
		string(valid),
		string(union),
		string(invalid),
	}
	for i, want := range wants {
		if got := string(converted[i].InputSchema); got != want {
			t.Fatalf("tool %q input_schema = %q, want %q", converted[i].Name, got, want)
		}
	}

	// Valid and union schemas must still marshal successfully, while the
	// preserved invalid raw schema must fail rather than being sanitized.
	for _, tool := range converted {
		switch tool.Name {
		case "valid", "union":
			if _, err := json.Marshal(tool); err != nil {
				t.Fatalf("valid/union input_schema must marshal (tool %q): %v", tool.Name, err)
			}
		case "invalid":
			if _, err := json.Marshal(tool); err == nil {
				t.Fatalf("invalid raw input_schema must not be sanitized or marshaled successfully: %s", tool.InputSchema)
			}
		}
	}

	encoded, err := json.Marshal(converted[0])
	if err != nil {
		t.Fatalf("marshal converted tool: %v", err)
	}
	if strings.Contains(string(encoded), `"input_schema":null`) {
		t.Fatalf("missing parameters must not serialize as input_schema:null: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"input_schema":`+defaultAnthropicInputSchemaJSON) {
		t.Fatalf("missing parameters must serialize Claude's minimal object schema: %s", encoded)
	}
}
