package openai

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func imageOptionsInbound(t *testing.T, body string) *model.InternalLLMRequest {
	t.Helper()
	req, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestResponsesHostedImageRawPrecedenceAndOrder(t *testing.T) {
	const tool = `{"future_key":{"keep":true},"type":"image_generation","model":"img-original","frame_count":0,"watermark":false,"svg":{"future":0}}`
	for _, tc := range []struct {
		name, member string
	}{
		{"present", `"safety_identifier":"caller",`},
		{"absent", ""},
		{"explicit-empty", `"safety_identifier":"",`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"tools":[` + tool + `],` + tc.member + `"tool_choice":{"type":"image_generation"},"input":"draw","model":"main"}`
			req := imageOptionsInbound(t, body)
			if len(req.Tools) != 1 || req.Tools[0].ImageGeneration == nil {
				t.Fatal("missing typed tool")
			}
			req.Tools[0].ImageGeneration.Model = "typed-must-not-win"
			mode := "auto"
			req.ToolChoice = &model.ToolChoice{ToolChoice: &mode}
			wire, err := json.Marshal(ConvertToResponsesRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			if string(wire) != body {
				t.Fatalf("raw tool, choice, identifier or member order changed\n got %s\nwant %s", wire, body)
			}
		})
	}
}

func TestResponsesHostedImageRebuildWithoutRaw(t *testing.T) {
	const svg = `{"model":"svg-model","reasoning":{"effort":"low"},"future":[0,false]}`
	const body = `{"model":"main","input":"draw","safety_identifier":"caller","tool_choice":{"type":"image_generation"},"tools":[{"type":"image_generation","model":"img","action":"edit","complexity":"high","frame_count":0,"frame_duration_ms":80,"svg":` + svg + `,"watermark":true}]}`
	req := imageOptionsInbound(t, body)
	req.ResponsesToolsRaw = nil
	req.ResponsesToolChoiceRaw = nil
	req.ResponsesInputRaw = nil
	req.ResponsesKeyOrder = nil
	if len(req.Tools) != 1 || req.Tools[0].ImageGeneration == nil {
		t.Fatal("missing image tool")
	}
	img := req.Tools[0].ImageGeneration
	if string(img.SVG) != svg {
		t.Fatalf("nested SVG: %s", img.SVG)
	}
	rebuilt := ConvertToResponsesRequest(req)
	img.SVG[0] = '!' // Outbound raw JSON must not alias the internal option.
	wire, err := json.Marshal(rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model", "safety_identifier", "tool_choice", "tools"} {
		var a, b any
		if err := json.Unmarshal(got[key], &a); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if err := json.Unmarshal(want[key], &b); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: got %s; want %s", key, got[key], want[key])
		}
	}
}

func TestResponsesHostedImageRebuildOmitsUnsetOptions(t *testing.T) {
	req := imageOptionsInbound(t, `{"model":"main","input":"draw","tools":[{"type":"image_generation","safety_identifier":"not-top-level"}]}`)
	req.ResponsesToolsRaw = nil
	out := ConvertToResponsesRequest(req)
	if out.SafetyIdentifier != nil {
		t.Fatal("nested option promoted to top level")
	}
	wire, err := json.Marshal(out.Tools)
	if err != nil {
		t.Fatal(err)
	}
	if string(wire) != `[{"type":"image_generation"}]` {
		t.Fatalf("invented options: %s", wire)
	}
}

func TestResponsesHostedImageRebuildToolChoice(t *testing.T) {
	for _, tc := range []struct{ name, choice, want string }{
		{"image", `{"type":" ImAgE_GeNeRaTiOn "}`, `{"type":"image_generation"}`},
		{"named-function", `{"type":"function","name":"lookup"}`, `{"type":"function","name":"lookup"}`},
		{"unnamed-function", `{"type":"function"}`, ""},
		{"empty-type", `{"type":""}`, ""},
		{"auto", `"auto"`, `"auto"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := imageOptionsInbound(t, `{"model":"main","input":"draw","tool_choice":`+tc.choice+`}`)
			req.ResponsesToolChoiceRaw = nil
			wire, err := json.Marshal(ConvertToResponsesRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["tool_choice"]) != tc.want {
				t.Errorf("got %s, want %q", wire, tc.want)
			}
		})
	}
	for _, alias := range []string{"function", "", " tool "} {
		choice := &model.ToolChoice{NamedToolChoice: &model.NamedToolChoice{Type: alias, Function: model.ToolFunction{Name: "  "}}}
		if got := convertToolChoiceToResponses(choice); got != nil {
			t.Errorf("empty-name %q not omitted: %+v", alias, got)
		}
	}
}
