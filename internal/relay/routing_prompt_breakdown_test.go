package relay

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func promptStrPtr(s string) *string { return &s }
func promptIntPtr(n int) *int       { return &n }

func TestModelContextWindowFamilies(t *testing.T) {
	cases := []struct {
		model string
		want  int
	}{
		{"claude-sonnet-4-5[1m]", 1_000_000},
		{"anthropic/claude-opus-4-1-1m", 1_000_000},
		{"claude-3-5-sonnet-20241022", 200_000},
		{"claude-opus-4-1", 200_000},
		{"gemini-2.5-pro", 1_048_576},
		{"gemini-3-pro-preview", 1_048_576},
		{"gpt-4.1", 1_048_576},
		{"gpt-4.1-mini", 1_048_576},
		{"gpt-5", 400_000},
		{"gpt-5.1-codex", 400_000},
		{"gpt-5.2", 400_000},
		{"gpt-5.3-codex", 400_000},
		{"gpt-5.4-mini", 400_000},
		{"gpt-5.5-nano-high", 400_000},
		{"gpt-5.4", 1_050_000},
		{"gpt-5.5", 1_050_000},
		{"gpt-5.6-minimal", 1_050_000},
		{"gpt-6.3-astra", 1_050_000},
		{"openai/gpt-6.3-astra-xhigh", 1_050_000},
		{"o1-preview", 200_000},
		{"o3-mini", 200_000},
		{"o4-mini", 200_000},
		{"qwen3-235b-a22b", 131_072},
		{"qwq-32b", 131_072},
		{"gpt-4o", 128_000},
		{"deepseek-chat", 128_000},
		{"glm-4.6", 128_000},
		{"kimi-k2", 128_000},
		{"unknown-model", 128_000},
		{"", 128_000},
	}
	for _, c := range cases {
		if got := estimateModelWindow(c.model); got != c.want {
			t.Errorf("estimateModelWindow(%q) = %d, want %d", c.model, got, c.want)
		}
	}
}

func TestEstimatePromptTextByWidth(t *testing.T) {
	if got := estimatePromptText("abcdefgh"); got != 2 {
		t.Fatalf("ascii 8 bytes = %d tokens, want 2", got)
	}
	if got := estimatePromptText("中文字符"); got != 2 {
		t.Fatalf("four CJK runes = %d tokens, want 2", got)
	}
	if got := estimatePromptText(""); got != 0 {
		t.Fatalf("empty = %d, want 0", got)
	}
	if estimatePromptText("中文字符") <= estimatePromptText("abcd") {
		t.Fatalf("CJK must cost more than the same number of ASCII runes")
	}
}

func TestBuildRoutingPromptNil(t *testing.T) {
	if got := BuildRoutingPrompt(nil, "claude-sonnet-4-5"); got != nil {
		t.Fatalf("nil request = %#v, want nil", got)
	}
}

func TestBuildRoutingPromptReturnsCanonicalConservedParts(t *testing.T) {
	instructions := "Instructions: " + strings.Repeat("stable-prefix ", 40)
	req := &tmodel.InternalLLMRequest{
		ResponsesInstructions: &instructions,
		Messages: []tmodel.Message{
			{Role: "system", Content: tmodel.MessageContent{Content: promptStrPtr(instructions)}},
			{Role: "developer", Content: tmodel.MessageContent{Content: promptStrPtr("<system-reminder>remember the budget</system-reminder>")}},
			{Role: "system", Content: tmodel.MessageContent{Content: promptStrPtr("<available_skills>skill-a: does a thing; skill-b: another")}},
			{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("Please inspect the request flow.")}},
			{Role: "assistant", Content: tmodel.MessageContent{Content: promptStrPtr("I will call the tool."), MultipleContent: []tmodel.MessageContentPart{
				{Type: "text", Text: promptStrPtr("Checking now.")},
				{Type: "image_url", ImageURL: &tmodel.ImageURL{URL: "https://secret.example/IMG_CANARY"}},
			}}},
			{Role: "tool", ToolCallID: promptStrPtr("call_1"), Content: tmodel.MessageContent{Content: promptStrPtr("RESULT_CANARY ok")}},
			{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("Thanks. Here is a document."), MultipleContent: []tmodel.MessageContentPart{
				{Type: "text", Text: promptStrPtr("Thanks. Here is a document.")},
				{Type: "file", File: &tmodel.File{Filename: "SECRET_FILE_NAME.pdf", FileData: "data:application/pdf;base64,SECRET_BASE64", FileURL: "https://secret.example/file"}},
			}}},
		},
		Tools: []tmodel.Tool{
			{Type: "function", Function: tmodel.Function{Name: "web_search", Description: "DESC_CANARY", Parameters: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)}},
			{Type: "function", Function: tmodel.Function{Name: "mcp__fetch__page", Description: "fetch a page", Parameters: json.RawMessage(`{"type":"object"}`)}},
		},
		ResponsesToolsRaw: []json.RawMessage{
			json.RawMessage(`{"type":"function","name":"web_search","description":"DESC_CANARY","parameters":{"type":"object"}}`),
			json.RawMessage(`{"type":"web_search_preview"}`),
			json.RawMessage(`{"type":"<script>","name":""}`),
		},
	}
	// The assistant declares the tool call the tool result refers back to.
	req.Messages[4].ToolCalls = []tmodel.ToolCall{{ID: "call_1", Type: "function", Function: tmodel.FunctionCall{Name: "mcp__fetch__page", Arguments: `{"url":"https://secret.example/ARG_CANARY"}`}}}

	prompt := BuildRoutingPrompt(req, "claude-sonnet-4-5")
	if prompt == nil || prompt.Window != 200_000 || prompt.Tokens <= 0 {
		t.Fatalf("prompt = %#v", prompt)
	}
	wantOrder := []string{"system", "tools", "skills", "memory", "files", "results", "chat"}
	gotOrder := make([]string, 0, len(prompt.Parts))
	got := map[string]RoutingPromptPart{}
	total := 0
	for _, part := range prompt.Parts {
		gotOrder = append(gotOrder, part.Kind)
		got[part.Kind] = part
		total += part.Tokens
		items := 0
		for _, item := range part.Items {
			items += item.Tokens
		}
		if items != part.Tokens {
			t.Errorf("%s: item tokens %d != part tokens %d", part.Kind, items, part.Tokens)
		}
	}
	if total != prompt.Tokens {
		t.Fatalf("part tokens %d != prompt tokens %d", total, prompt.Tokens)
	}
	if fmt.Sprint(gotOrder) != fmt.Sprint(wantOrder) {
		t.Fatalf("part order = %v, want %v", gotOrder, wantOrder)
	}
	if got["system"].Tokens == 0 {
		t.Fatal("system part must contain the instructions")
	}
	if got["memory"].Tokens == 0 {
		t.Fatal("system-reminder/AGENTS.md markers must count as memory")
	}
	if got["skills"].Tokens == 0 {
		t.Fatal("available_skills marker must count as skills")
	}
	if got["files"].Tokens != 2*routingMediaTokens {
		t.Fatalf("files = %d, want %d (image + document)", got["files"].Tokens, 2*routingMediaTokens)
	}
	var webSearch, rawOnly, resultItem bool
	for _, item := range got["tools"].Items {
		if item.Name == "web_search" {
			webSearch = true
			if item.Count != 1 {
				t.Errorf("web_search deduped count = %d, want 1", item.Count)
			}
			if item.Tokens <= estimatePromptText("web_search") {
				t.Errorf("web_search tokens must include description/schema: %d", item.Tokens)
			}
		}
		if item.Name == "web_search_preview" {
			rawOnly = true
		}
	}
	if !webSearch || !rawOnly {
		t.Fatalf("tools = %#v, want normalized and raw-only builtin", got["tools"].Items)
	}
	for _, item := range got["results"].Items {
		if item.Name == "mcp__fetch__page" && item.Tag == "mcp" && item.Tokens > 0 {
			resultItem = true
		}
	}
	if !resultItem {
		t.Fatalf("results = %#v, want a result named by ToolCallID -> prior ToolCalls.Function.Name", got["results"].Items)
	}
	encoded, _ := json.Marshal(prompt)
	for _, canary := range []string{"CANARY", "secret.example", "SECRET_FILE_NAME", "SECRET_BASE64", "ARG_CANARY", "RESULT_CANARY", "DESC_CANARY", "SCHEMA_CANARY", "<script>"} {
		if strings.Contains(string(encoded), canary) {
			t.Errorf("privacy leak: %q appears in %s", canary, encoded)
		}
	}
}

func TestBuildRoutingPromptCountsInstructionsOnce(t *testing.T) {
	instructions := "You are a careful coding agent. " + strings.Repeat("rules ", 30)
	without := &tmodel.InternalLLMRequest{
		ResponsesInstructions: &instructions,
		Messages:              []tmodel.Message{{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("hello")}}},
	}
	duplicated := &tmodel.InternalLLMRequest{
		ResponsesInstructions: &instructions,
		Messages: []tmodel.Message{
			{Role: "system", Content: tmodel.MessageContent{Content: promptStrPtr(instructions)}},
			{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("hello")}},
		},
	}
	a := BuildRoutingPrompt(without, "gpt-5")
	b := BuildRoutingPrompt(duplicated, "gpt-5")
	if a.Tokens != b.Tokens {
		t.Fatalf("duplicated instructions counted twice: %d vs %d", a.Tokens, b.Tokens)
	}
	if a.Window != 400_000 || b.Window != 400_000 {
		t.Fatalf("window = %d/%d, want 400000", a.Window, b.Window)
	}
}

func TestBuildRoutingPromptKeepsLatestTurnsAndRollsUpOlder(t *testing.T) {
	req := &tmodel.InternalLLMRequest{}
	for i := 1; i <= 20; i++ {
		req.Messages = append(req.Messages,
			tmodel.Message{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr(fmt.Sprintf("question %d with some words", i))}},
			tmodel.Message{Role: "assistant", Content: tmodel.MessageContent{Content: promptStrPtr(fmt.Sprintf("answer %d with some words", i))}},
		)
	}
	prompt := BuildRoutingPrompt(req, "qwen3-32b")
	if prompt.Window != 131_072 {
		t.Fatalf("window = %d", prompt.Window)
	}
	var chat *RoutingPromptPart
	for i := range prompt.Parts {
		if prompt.Parts[i].Kind == "chat" {
			chat = &prompt.Parts[i]
		}
	}
	if chat == nil {
		t.Fatal("missing chat part")
	}
	if len(chat.Items) != routingPromptTurns+1 {
		t.Fatalf("chat items = %d, want %d", len(chat.Items), routingPromptTurns+1)
	}
	if chat.Items[0].Name != "earlier" || chat.Items[0].Tag != "more" || chat.Items[0].Count != 8 {
		t.Fatalf("older rollup = %#v, want earlier/more/8", chat.Items[0])
	}
	if chat.Items[1].Name != "9" || chat.Items[len(chat.Items)-1].Name != "20" {
		t.Fatalf("latest turn window = %s..%s, want 9..20", chat.Items[1].Name, chat.Items[len(chat.Items)-1].Name)
	}
	sum := 0
	for _, item := range chat.Items {
		sum += item.Tokens
	}
	if sum != chat.Tokens {
		t.Fatalf("chat item sum %d != part %d", sum, chat.Tokens)
	}
}

func TestBuildRoutingPromptCapsLargeToolList(t *testing.T) {
	req := &tmodel.InternalLLMRequest{}
	for i := 0; i < 30; i++ {
		req.Tools = append(req.Tools, tmodel.Tool{Type: "function", Function: tmodel.Function{
			Name: fmt.Sprintf("tool_%02d", i), Description: strings.Repeat("x", i+1), Parameters: json.RawMessage(`{"type":"object"}`),
		}})
	}
	prompt := BuildRoutingPrompt(req, "glm-4.6")
	var tools *RoutingPromptPart
	for i := range prompt.Parts {
		if prompt.Parts[i].Kind == "tools" {
			tools = &prompt.Parts[i]
		}
	}
	if tools == nil {
		t.Fatal("missing tools part")
	}
	if len(tools.Items) != routingPromptMoreItems+1 {
		t.Fatalf("tools items = %d, want %d", len(tools.Items), routingPromptMoreItems+1)
	}
	more := tools.Items[len(tools.Items)-1]
	if more.Name != "more" || more.Tag != "more" || more.Count != 6 {
		t.Fatalf("more item = %#v, want more/more/6", more)
	}
	seen := map[string]bool{}
	for _, item := range tools.Items[:routingPromptMoreItems] {
		if seen[item.Name] {
			t.Fatalf("duplicate tool item %q", item.Name)
		}
		seen[item.Name] = true
	}
	sum := 0
	for _, item := range tools.Items {
		sum += item.Tokens
	}
	if sum != tools.Tokens {
		t.Fatalf("tool item sum %d != part %d", sum, tools.Tokens)
	}
}

func TestBuildRoutingPromptDoesNotMutateRequest(t *testing.T) {
	req := &tmodel.InternalLLMRequest{
		Model: "claude-sonnet-4-5",
		Messages: []tmodel.Message{
			{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("hello")}},
			{Role: "assistant", ToolCalls: []tmodel.ToolCall{{ID: "call_1", Function: tmodel.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
			{Role: "tool", ToolCallID: promptStrPtr("call_1"), Content: tmodel.MessageContent{Content: promptStrPtr("result")}},
		},
		Tools: []tmodel.Tool{{Type: "function", Function: tmodel.Function{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}}},
	}
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	BuildRoutingPrompt(req, req.Model)
	after, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("request mutated:\nbefore %s\nafter  %s", before, after)
	}
}

func TestBuildRoutingPromptIsDeterministic(t *testing.T) {
	req := &tmodel.InternalLLMRequest{
		Messages: []tmodel.Message{
			{Role: "user", Content: tmodel.MessageContent{Content: promptStrPtr("hello 世界")}},
			{Role: "assistant", Content: tmodel.MessageContent{Content: promptStrPtr("hi")}},
		},
		Tools: []tmodel.Tool{
			{Type: "function", Function: tmodel.Function{Name: "b_tool", Description: "b"}},
			{Type: "function", Function: tmodel.Function{Name: "a_tool", Description: "a"}},
		},
	}
	a, _ := json.Marshal(BuildRoutingPrompt(req, "gpt-4o"))
	b, _ := json.Marshal(BuildRoutingPrompt(req, "gpt-4o"))
	if string(a) != string(b) {
		t.Fatalf("non-deterministic prompt:\n%s\n%s", a, b)
	}
}

func TestRoutingWindowFollowsAttemptThenWinner(t *testing.T) {
	first := &RoutingPrompt{Window: 128000, Tokens: 42}
	trace := RoutingTrace{Model: "alias", Prompt: first, Tries: []RoutingTry{{ChannelID: 1, UpstreamModel: "muse-ember-1.1"}}}
	trace.RefreshRoutingWindow()
	if trace.Prompt.Window != 1048576 || first.Window != 128000 || trace.Prompt.Tokens != 42 {
		t.Fatal(trace.Prompt)
	}
	trace.Tries[0].RaceMode = true
	trace.RefreshRoutingWindow()
	if trace.Prompt.WindowModel != "alias" {
		t.Fatal("pending race selected winner")
	}
	trace.Status, trace.ServedModel = "success", "openai/gpt-6.2-sol"
	trace.RefreshRoutingWindow()
	if ModelContextWindow("gpt-6.2-sol") != 1050000 || trace.Prompt.Window != 1050000 || trace.Prompt.MaxOutput != 128000 {
		t.Fatal(trace.Prompt)
	}
}

func TestRoutingSessionKeyRequiresConversationIdentity(t *testing.T) {
	if RoutingSessionKey("same-user", "body:user") != "" || RoutingSessionKey("sticky", "moxia:request_fingerprint") != "" {
		t.Fatal("caller-level or guessed identity must not label a session")
	}
	if RoutingSessionKey("a", "header:X-Session-Id") != "a" {
		t.Fatal("explicit session was dropped")
	}
}
