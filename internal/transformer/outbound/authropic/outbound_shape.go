package authropic

// canonicalAnthropicRequestKeyOrder is the top-level member order that a genuine Claude CLI
// puts on the wire for POST /v1/messages. Octopus rebuilds every outbound Anthropic body in
// this order no matter how the downstream client ordered its own JSON.
//
// Why: replaying the client's own order looks correct when the client *is* the CLI, but a
// non-CLI client (SDK, curl, another gateway) sends its own order — frequently alphabetical
// (max_tokens, messages, model, ...). Replaying that leaks a non-CLI byte shape upstream and
// breaks the "outbound must be byte-identical to the real CLI" shape contract.
//
// Derived from captured golden wire baselines of direct CLI requests on 2026-10-10:
// POST /v1/messages with beta=true.
// Keep in sync with the CLI, not with any client.
var canonicalAnthropicRequestKeyOrder = []string{
	"model",
	"messages",
	"system",
	"tools",
	"metadata",
	"max_tokens",
	"thinking",
	"context_management",
	"safeguards",
	"output_config",
	"stream",
}
