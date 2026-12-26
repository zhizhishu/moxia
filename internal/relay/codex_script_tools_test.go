package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	inopenai "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	outopenai "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestScriptResponsesToolsOwnInstructionPolicy(t *testing.T) {
	const tools = `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	const choice = `{"type":"function","name":"lookup"}`
	const arrayInput = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"lookup"}]}]`
	for _, tc := range []struct {
		name, input, extra, wantTools, wantChoice, wantInstructions string
	}{
		{"implicit_choice", `"lookup"`, `,"tools":` + tools, tools, `"auto"`, ""},
		{"function_auto", `"lookup"`, `,"tools":` + tools + `,"tool_choice":"auto"`, tools, `"auto"`, ""},
		{"named_function", arrayInput, `,"tools":` + tools + `,"tool_choice":` + choice, tools, choice, ""},
		{"explicit_policy", `"lookup"`, `,"tools":` + tools + `,"tool_choice":"none","instructions":"Custom policy"`, tools, `"none"`, "Custom policy"},
		{"empty_tools", `"lookup"`, `,"tools":[]`, "[]", "", codexDefaultInstructions},
		{"omitted_tools", `"lookup"`, "", "", "", codexDefaultInstructions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`{"model":"gpt-5.5","input":` + tc.input + tc.extra + `}`)
			req, err := (&inopenai.ResponseInbound{}).TransformRequest(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			ra := &relayAttempt{
				relayRequest: &relayRequest{c: c, inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: req},
				channel:      &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
			}
			if err := ra.prepareCodexRequestShape(); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(outopenai.ConvertToResponsesRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatal(err)
			}
			if tc.wantInstructions == "" {
				if _, exists := wire["instructions"]; exists {
					t.Fatal("unexpected synthesized instructions on a caller-owned tool request")
				}
			} else {
				var instructions string
				if err := json.Unmarshal(wire["instructions"], &instructions); err != nil || instructions != tc.wantInstructions {
					t.Fatalf("instructions changed: %s", wire["instructions"])
				}
			}
			if tc.wantTools != "" && string(wire["tools"]) != tc.wantTools {
				t.Fatalf("tools changed: %s", wire["tools"])
			}
			if tc.wantChoice != "" && string(wire["tool_choice"]) != tc.wantChoice {
				t.Fatalf("tool_choice changed: %s", wire["tool_choice"])
			}
			if tc.input == arrayInput && string(wire["input"]) != arrayInput {
				t.Fatalf("input changed: %s", wire["input"])
			}
		})
	}
}
