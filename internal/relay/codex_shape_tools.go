package relay

import (
	"encoding/json"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func defaultCodexTools() []transformerModel.Tool {
	return []transformerModel.Tool{
		codexFunctionTool(
			"shell_command",
			"Runs a Powershell command (Windows) and returns its output.",
			`{"additionalProperties":false,"properties":{"command":{"description":"The shell script to execute in the user's default shell","type":"string"},"justification":{"description":"Only set if sandbox_permissions is \"require_escalated\". Request approval from the user to run this command outside the sandbox.","type":"string"},"login":{"description":"Whether to run the shell with login semantics. Defaults to true.","type":"boolean"},"prefix_rule":{"description":"Only specify when sandbox_permissions is require_escalated. Suggest a prefix command pattern for similar future requests.","items":{"type":"string"},"type":"array"},"sandbox_permissions":{"description":"Sandbox permissions for the command. Set to require_escalated to request running without sandbox restrictions; defaults to use_default.","type":"string"},"timeout_ms":{"description":"The timeout for the command in milliseconds","type":"number"},"workdir":{"description":"The working directory to execute the command in","type":"string"}},"required":["command"],"type":"object"}`,
		),
		codexFunctionTool(
			"update_plan",
			"Updates the task plan. At most one step can be in_progress at a time.",
			`{"additionalProperties":false,"properties":{"explanation":{"type":"string"},"plan":{"description":"The list of steps","items":{"additionalProperties":false,"properties":{"status":{"description":"One of: pending, in_progress, completed","type":"string"},"step":{"type":"string"}},"required":["step","status"],"type":"object"},"type":"array"}},"required":["plan"],"type":"object"}`,
		),
		codexFunctionTool(
			"request_user_input",
			"Request user input for one to three short questions and wait for the response.",
			`{"additionalProperties":false,"properties":{"questions":{"description":"Questions to show the user. Prefer 1 and do not exceed 3","items":{"additionalProperties":false,"properties":{"header":{"description":"Short header label shown in the UI (12 or fewer chars).","type":"string"},"id":{"description":"Stable identifier for mapping answers (snake_case).","type":"string"},"options":{"description":"Provide 2-3 mutually exclusive choices. The client may add a free-form Other option.","items":{"additionalProperties":false,"properties":{"description":{"description":"One short sentence explaining impact/tradeoff if selected.","type":"string"},"label":{"description":"User-facing label (1-5 words).","type":"string"}},"required":["label","description"],"type":"object"},"type":"array"},"question":{"description":"Single-sentence prompt shown to the user.","type":"string"}},"required":["id","header","question","options"],"type":"object"},"type":"array"}},"required":["questions"],"type":"object"}`,
		),
		codexFunctionTool(
			"view_image",
			"View a local image from the filesystem.",
			`{"additionalProperties":false,"properties":{"detail":{"description":"Optional detail override. Supported values are high and original.","enum":["high","original"],"type":"string"},"path":{"description":"Local filesystem path to an image file","type":"string"}},"required":["path"],"type":"object"}`,
		),
	}
}

func codexFunctionTool(name, description, parameters string) transformerModel.Tool {
	strict := false
	return transformerModel.Tool{
		Type: "function",
		Function: transformerModel.Function{
			Name:        name,
			Description: description,
			Parameters:  json.RawMessage(parameters),
			Strict:      &strict,
		},
	}
}

func addCodexResponsesInclude(req *transformerModel.InternalLLMRequest) {
	if req == nil {
		return
	}
	for _, item := range req.Include {
		if strings.EqualFold(strings.TrimSpace(item), codexReasoningEncryptedContentInclude) {
			return
		}
	}
	req.Include = append(req.Include, codexReasoningEncryptedContentInclude)
}

// NormalizeCodexReasoningEffort is the exported wrapper around
// normalizeCodexReasoningEffort for callers outside the relay package (notably
// internal/modeltest). The modeltest path also sends the Lite header, so the upstream
// applies the same effort rule and would 400 with `level "minimal" not supported`
// without this remap.
func NormalizeCodexReasoningEffort(req *transformerModel.InternalLLMRequest) {
	normalizeCodexReasoningEffort(req)
}
