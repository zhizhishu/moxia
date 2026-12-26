package relay

import (
	"encoding/json"

	"github.com/samber/lo"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// The three top-level members a genuine Claude CLI puts on every POST /v1/messages, measured
// 22/22 in the archived golden captures (374 messages):
//
//	thinking           22/22
//	context_management 22/22
//	output_config      22/22
//
// A real CLI always sends them, so a non-CLI caller (pi / DSH / a plain SDK) produced a body
// that was missing keys the upstream expects from a CLI-shaped client. The values below are the
// measured ones, not invented: captured golden wire baselines from 2026-10-10 direct CLI requests.
//
// thinking / output_config are NOT a fixed value: they follow the "默认思考强度" setting
// (claude_cli_reasoning_effort) through applyClaudeDefaultEffort, so the switch never forces
// effort=high behind the operator's back. When that setting is 不补 / the client chose its own
// thinking / a model guard skipped it, these two members are left as they are.
//
// context_management (clear_thinking_20251015, keep=all) is only legal while thinking is
// enabled or adaptive; it is marked as injected so the Anthropic outbound drops it otherwise
// (CLIProxyAPI injectClaudeCodeContextManagement).
// See claude_adaptive_display.md for why "omitted" (golden / print mode) and when the
// real CLI sends "summarized" instead.
var (
	claudeCLIShapeThinking          = json.RawMessage(`{"type":"adaptive","display":"omitted"}`)
	claudeCLIShapeContextManagement = json.RawMessage(`{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`)
)

func claudeCLIShapeOutputConfig(effort string) json.RawMessage {
	return json.RawMessage(`{"effort":"` + effort + `"}`)
}

// ensureClaudeCLIShapeTopLevelKeys completes the CLI-shaped top-level members on a request whose
// caller is not itself a CLI. Reached from the same place as ensureClaudeMetadataUserID, so the
// relay's Anthropic outbound carries the same body shape a genuine CLI would have sent.
//
// Never touches:
//   - a CLI-shaped caller's body (it already sends these; pass-through stays pass-through),
//   - a value the caller did send (only absent members are filled),
//   - tool_choice / temperature / top_p (a real CLI sends those in 0% of captures, so adding them
//     would move away from the real shape, not toward it),
//   - any non-Anthropic channel or a channel whose cloak is off,
//   - a thinking / effort choice the caller made (only the default-effort fill is mirrored).
//
// Caller-provided safeguards describe client state; never synthesize or remove them.
//
// It must also run AFTER prepareClaudePlainClientShape: that path decides whether the caller is a
// plain client by asking whether its body already carries the CLI members, so filling them earlier
// would make a plain client look native and silently drop the fallback agent tool set.
func (ra *relayAttempt) ensureClaudeCLIShapeTopLevelKeys() {
	if ra == nil || ra.internalRequest == nil {
		return
	}
	// Attempt-scoped: a previous hop's injection must not make this hop drop a client value.
	ra.internalRequest.TransformOptions.ClaudeContextManagementInjected = false
	if ra.channel == nil || ra.c == nil {
		return
	}
	if ra.channel.Type != outbound.OutboundTypeAnthropic {
		return
	}
	if !shouldApplyChannelCloak(ra.channel.Cloak) {
		return
	}
	// A genuine CLI caller owns its own shape; completing it would rewrite the caller's body
	// (filling thinking would switch thinking ON for a client that chose to leave it out). So it is
	// left alone — but a CLI-shaped caller MISSING these members is an anomaly worth a warning: a
	// real CLI sends all three on every request (22/22), so this is either a spoofed User-Agent or
	// a trimmed client, and the operator should know the body is not what the shape suggests.
	if clientIsCLIShaped(ra.c.Request) {
		if missing := missingClaudeCLIShapeKeys(ra.internalRequest); len(missing) > 0 {
			log.Warnf("claude CLI shape: a CLI-shaped caller is missing top-level %v — leaving the body exactly as the caller sent it "+
				"(a genuine CLI sends all three on every request, so this is a spoofed fingerprint or a trimmed client; "+
				"completing them would switch thinking on for a client that chose to leave it out, so it stays the caller's call)",
				missing)
		}
		return
	}
	enabled, err := op.SettingGetBool(dbmodel.SettingKeyRelayClaudeCLIShapeKeys)
	if err != nil || !enabled {
		return
	}

	req := ra.internalRequest
	// thinking / output_config: only when applyClaudeDefaultEffort filled an effort on this
	// attempt (client sent nothing, setting is not 不补, model guard passed). Writing the raw
	// CLI form instead of the internal ReasoningEffort/AdaptiveThinking pair keeps the golden
	// byte shape ({"type":"adaptive","display":"omitted"}); the effort is the same one.
	thinkingFilled := false
	if effort := ra.claudeDefaultEffort; effort != "" && len(req.AnthropicThinking) == 0 && len(req.AnthropicOutputConfig) == 0 {
		req.AnthropicThinking = claudeCLIShapeThinking
		req.AnthropicOutputConfig = claudeCLIShapeOutputConfig(effort)
		thinkingFilled = true
	}
	if len(req.AnthropicContextManagement) == 0 {
		req.AnthropicContextManagement = claudeCLIShapeContextManagement
		req.TransformOptions.ClaudeContextManagementInjected = true
	}

	log.Infof("claude CLI shape: completed top-level %scontext_management for a non-CLI caller (effort=%s from %s; context_management is dropped if thinking ends up off); key %s=false disables",
		lo.Ternary(thinkingFilled, "thinking/output_config/", ""),
		lo.Ternary(thinkingFilled, ra.claudeDefaultEffort, "unchanged"), dbmodel.SettingKeyClaudeCLIReasoningEffort, dbmodel.SettingKeyRelayClaudeCLIShapeKeys)
}

// missingClaudeCLIShapeKeys lists the CLI-shaped top-level members this request does not carry.
func missingClaudeCLIShapeKeys(req *model.InternalLLMRequest) []string {
	if req == nil {
		return nil
	}
	var missing []string
	if len(req.AnthropicThinking) == 0 {
		missing = append(missing, "thinking")
	}
	if len(req.AnthropicContextManagement) == 0 {
		missing = append(missing, "context_management")
	}
	if len(req.AnthropicOutputConfig) == 0 {
		missing = append(missing, "output_config")
	}
	return missing
}
