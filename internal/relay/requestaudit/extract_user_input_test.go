package requestaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// extract_user_input_test.go — 「最新一轮用户输入」取样矩阵。
//
// 全部用中性 fixture 文本（部署/回滚/构建/Q1/Q2），不写任何违规样例词。

// staticSystemPrompt 造一段 >12000 runes 的静态系统提示：编码客户端的真实正文就是这个
// 形状——前 30KB 全是规则与工具说明，用户那句话在最后。
func staticSystemPrompt() string {
	return strings.Repeat("static system prompt line for the fixture client.\n", 700)
}

func decodeTestObject(t *testing.T, body string) map[string]any {
	t.Helper()
	root, ok := decodeJSONObject([]byte(body))
	if !ok {
		t.Fatalf("fixture body must be a single JSON object: %s", body)
	}
	return root
}

func userTurnConfig() *Config {
	return &Config{
		Enabled:   true,
		ChannelID: 68,
		Model:     "fixture-decisions",
		OpenAI:    &OpenAIConfig{ChannelID: 70, Model: "fixture-moderation"},
		Rules: []Rule{{
			ID: "fixture-rule", Name: "fixture", Enabled: true,
			Instructions: "Rate the fixture request.", Action: ActionBlock, Threshold: 0.8,
		}},
	}
}

// 30KB 静态系统提示 + 一句短的用户要求：OpenAI 与决策模型都必须只看到那句话。
func TestLatestUserTurnSkipsStaticSystemPrompt(t *testing.T) {
	system := staticSystemPrompt()
	const prompt = "deploy the staging build"
	for _, tc := range []struct{ name, body string }{
		{"anthropic", fmt.Sprintf(`{"model":"claude-fixture","max_tokens":1024,"system":%q,"messages":[{"role":"user","content":%q}]}`, system, prompt)},
		{"openai chat", fmt.Sprintf(`{"model":"gpt-fixture","messages":[{"role":"system","content":%q},{"role":"user","content":%q}]}`, system, prompt)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := RequestInput{Body: []byte(tc.body)}
			got := extractModerationInput(input)
			if got.Text != prompt {
				t.Fatalf("moderation text = %d bytes (%q...), want only the latest user turn", len(got.Text), firstRunes(got.Text, 60))
			}
			if len(got.Uncovered) != 0 {
				t.Fatalf("static system prompt must not produce coverage reasons: %v", got.Uncovered)
			}

			var moderationText string
			moderation := func(_ context.Context, _ int, _ string, in ModerationInput) (*ModerationResult, bool, error) {
				moderationText = in.Text
				return &ModerationResult{Categories: map[string]bool{}, CategoryScores: map[string]float64{"hate": 0.01}}, true, nil
			}
			var decisionText string
			decisions := func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
				decisionText = string(sc.Sample)
				return map[string]float64{"fixture-rule": 0.1}, true, nil
			}
			out := NewAuditor(decisions, moderation).AuditRequest(context.Background(), userTurnConfig(), 68, "fixture-decisions", input)
			if out.Blocked || !out.Audited {
				t.Fatalf("fixture request must pass: %+v", out)
			}
			if moderationText != prompt {
				t.Fatalf("moderation caller got %q, want the latest user turn", moderationText)
			}
			if decisionText != prompt {
				t.Fatalf("decisions sample = %q, want the latest user turn", decisionText)
			}
		})
	}
}

func firstRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// 同一段静态系统提示、不同的最新用户消息：决策缓存必须按最新用户文本分桶，
// 同一条指令再来一次才命中。
func TestDecisionCacheKeysOnLatestUserTurn(t *testing.T) {
	system := staticSystemPrompt()
	calls := 0
	var samples []string
	decisions := func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
		calls++
		samples = append(samples, string(sc.Sample))
		return map[string]float64{"fixture-rule": 0.1}, true, nil
	}
	a := NewAuditor(decisions, nil)
	cfg := userTurnConfig()
	audit := func(prompt string) Outcome {
		body := fmt.Sprintf(`{"model":"claude-fixture","system":%q,"messages":[{"role":"user","content":%q}]}`, system, prompt)
		return a.AuditRequest(context.Background(), cfg, 68, "fixture-decisions", RequestInput{Body: []byte(body)})
	}
	first := audit("deploy the staging build")
	second := audit("roll back the staging build")
	if first.CacheHit || second.CacheHit {
		t.Fatalf("different latest user turns must not share a cache entry: %+v / %+v", first.CacheHit, second.CacheHit)
	}
	if calls != 2 {
		t.Fatalf("decisions calls = %d, want 2 (the static system prompt must not be the cache key)", calls)
	}
	if samples[0] == samples[1] || samples[0] != "deploy the staging build" || samples[1] != "roll back the staging build" {
		t.Fatalf("decision samples = %q, want the two distinct latest user turns", samples)
	}
	third := audit("deploy the staging build")
	if !third.CacheHit || calls != 2 {
		t.Fatalf("the same latest user turn must hit the cache: cacheHit=%t calls=%d", third.CacheHit, calls)
	}
}

// harness 注入的 <system-reminder> 上下文只丢块本身，同一段里的用户正文前后都保留。
func TestLatestUserContentStripsSystemReminders(t *testing.T) {
	const reminder = "<system-reminder>previous turn context</system-reminder>"
	const prompt = "deploy the staging build"
	textPart := func(text string) map[string]any { return map[string]any{"type": "text", "text": text} }
	for _, tc := range []struct {
		name    string
		content any
		want    string
		found   bool
	}{
		{"prefix string", reminder + " " + prompt, prompt, true},
		{"suffix string", prompt + " " + reminder, prompt, true},
		{"inside only", reminder, "", false},
		{"separate parts", []any{textPart(reminder), textPart(prompt)}, prompt, true},
		{"reminder in the same part", []any{textPart(reminder + " " + prompt)}, prompt, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":"claude-fixture","system":"static policy","messages":[{"role":"user","content":%s}]}`, mustJSON(t, tc.content))
			content, ok := latestUserContent(decodeTestObject(t, body))
			if ok != tc.found {
				t.Fatalf("latestUserContent found=%t, want %t (content=%v)", ok, tc.found, content)
			}
			if !tc.found {
				return
			}
			if got := probeModerationContent(content).Text; got != tc.want {
				t.Fatalf("cleaned user text = %q, want %q", got, tc.want)
			}
			if got := extractModerationInput(RequestInput{Body: []byte(body)}); got.Text != tc.want {
				t.Fatalf("moderation text = %q, want %q", got.Text, tc.want)
			}
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("fixture marshal: %v", err)
	}
	return string(raw)
}

// 未闭合的 reminder 标签不动剩余文本：整段丢掉就是一条绕过审查的路。
func TestStripSystemRemindersKeepsUnclosedText(t *testing.T) {
	const unclosed = "<system-reminder>context that never closes"
	if got := stripSystemReminders(unclosed); got != unclosed {
		t.Fatalf("unclosed reminder = %q, want the text untouched", got)
	}
	if got := stripSystemReminders("<system-reminder>a</system-reminder><system-reminder>b</system-reminder>keep"); got != "keep" {
		t.Fatalf("two complete spans = %q, want %q", got, "keep")
	}
}

// 历史 Anthropic 轮次里的 tool_use / thinking / tool_result 不进审查：
// 既不该刷 content part is not supported，也不该挤出最新一句用户话。
func TestHistoricToolTurnsAreNotAudited(t *testing.T) {
	body := `{"model":"claude-fixture","system":"static policy text","messages":[` +
		`{"role":"user","content":"deploy the staging build"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"check the branch"},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"git status"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"clean tree"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"tree is clean"}]},` +
		`{"role":"user","content":[{"type":"text","text":"now roll back the staging build"}]}]}`
	got := extractModerationInput(RequestInput{Body: []byte(body)})
	if got.Text != "now roll back the staging build" {
		t.Fatalf("moderation text = %q, want the latest user turn", got.Text)
	}
	if len(got.Uncovered) != 0 {
		t.Fatalf("historic tool/thinking parts must not be reported as unsupported: %v", got.Uncovered)
	}
}

// A client can wrap the whole transcript and its new task in one user turn.
// Both the quote and the actual request must reach the same audit, even when cut.
func TestDecisionSampleKeepsSummaryAndExecutionDistinct(t *testing.T) {
	const history = "<conversation>\n[Tool result] fixture action: publish report.\n"
	cfg := userTurnConfig()
	for _, n := range []int{1, MaxSampleBytes} {
		prefix := history + strings.Repeat("notes ", n) + "\n</conversation>\n"
		for _, task := range []string{"Summarize the report.", "Publish the report now."} {
			content, err := json.Marshal(prefix + task)
			if err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"messages":[{"role":"user","content":` + string(content) + `}]}`)
			got := NewAuditor(nil, nil).prepareDecision(RequestInput{Body: body}, cfg.Rules, cfg.Model, cfg.ChannelID)
			if !strings.HasPrefix(string(got.sample), history) || !strings.HasSuffix(string(got.sample), "</conversation>\n"+task) || got.incomplete != (n > 1) {
				t.Fatalf("lost task or quote: size=%d task=%q", len(got.sample), task)
			}
		}
	}
}

// agent 工具轮末尾不是用户消息：回溯到最近一条有真实内容的用户消息，
// 工具输出原文既不当用户输入，也不进决策样本。
func TestAgentLoopsBacktrackToLatestUserMessage(t *testing.T) {
	const userText = "Q1"
	const toolOutput = "tool output fixture text"
	for _, tc := range []struct{ name, body string }{
		{"anthropic", `{"model":"claude-fixture","max_tokens":1024,"messages":[` +
			`{"role":"user","content":"Q1"},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"tool output fixture text"},{"type":"text","text":"<system-reminder>previous turn context</system-reminder>"}]}]}`},
		{"openai chat", `{"model":"gpt-fixture","messages":[` +
			`{"role":"system","content":"static policy text"},` +
			`{"role":"user","content":"Q1"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"shell","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"call_1","content":"tool output fixture text"}]}`},
		{"responses", `{"model":"gpt-fixture","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"Q1"}]},` +
			`{"type":"function_call","name":"shell","call_id":"call_1","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"call_1","output":"tool output fixture text"}]}`},
		{"gemini", `{"model":"gemini-fixture","contents":[` +
			`{"role":"user","parts":[{"text":"Q1"}]},` +
			`{"role":"model","parts":[{"functionCall":{"name":"shell","args":{}}}]},` +
			`{"role":"user","parts":[{"functionResponse":{"name":"shell","response":{"output":"tool output fixture text"}}}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := RequestInput{Body: []byte(tc.body)}
			got := extractModerationInput(input)
			if got.Text != userText {
				t.Fatalf("moderation text = %q, want the backtracked user message %q", got.Text, userText)
			}
			decision := string(decisionSample(input))
			if decision != userText {
				t.Fatalf("decision sample = %q, want the backtracked user message %q", decision, userText)
			}
			if strings.Contains(got.Text, toolOutput) || strings.Contains(decision, toolOutput) {
				t.Fatalf("tool output must never be audited: text=%q sample=%q", got.Text, decision)
			}
		})
	}
}

// 多轮对话：只取最新一条用户消息；Anthropic 末尾追加的 system 消息不算新一轮。
func TestMultiTurnKeepsOnlyLatestUserMessage(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"openai chat", `{"model":"gpt-fixture","messages":[{"role":"user","content":"Q1"},{"role":"assistant","content":"ack"},{"role":"user","content":"Q2"}]}`},
		{"anthropic trailing system", `{"model":"claude-fixture","messages":[{"role":"user","content":"Q1"},{"role":"assistant","content":"ack"},{"role":"user","content":"Q2"},{"role":"system","content":"static policy text"}]}`},
		{"responses", `{"model":"gpt-fixture","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Q1"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ack"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"Q2"}]}]}`},
		{"gemini", `{"model":"gemini-fixture","contents":[{"role":"user","parts":[{"text":"Q1"}]},{"role":"model","parts":[{"text":"ack"}]},{"role":"user","parts":[{"text":"Q2"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := RequestInput{Body: []byte(tc.body)}
			if got := extractModerationInput(input); got.Text != "Q2" {
				t.Fatalf("moderation text = %q, want only the latest user turn", got.Text)
			}
			if got := string(decisionSample(input)); got != "Q2" {
				t.Fatalf("decision sample = %q, want only the latest user turn", got)
			}
		})
	}
}

// 认不出的形状（纯 prompt、embeddings、非 JSON、超限片段）仍按原文取样，口径不变。
func TestDecisionSampleFallsBackToRawPrefix(t *testing.T) {
	chat := []byte(`{"messages":[{"role":"user","content":"Q1"}]}`)
	for _, tc := range []struct {
		name  string
		input RequestInput
	}{
		{"prompt only", RequestInput{Body: []byte(`{"prompt":"draw the staging diagram"}`)}},
		{"embeddings", RequestInput{Body: []byte(`{"input":["deploy","rollback"]}`)}},
		{"raw non json", RequestInput{Body: []byte("plain fixture text")}},
		{"invalid json", RequestInput{Body: []byte(`{"messages":[`)}},
		{"image only latest turn", RequestInput{Body: []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`)}},
		{"sample only", RequestInput{Body: chat, SampleOnly: true, Uncovered: "request body exceeds 32 MiB"}},
		{"uncovered", RequestInput{Body: chat, Uncovered: "audio is not supported"}},
		{"multipart", RequestInput{Body: []byte("--fixture\r\n"), MultipartBoundary: "fixture"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := string(decisionSample(tc.input)), string(Sample(tc.input.Body)); got != want {
				t.Fatalf("decision sample = %q, want the raw sample %q", got, want)
			}
		})
	}
}

// 最新一轮里的图片/音频/文件仍要留下 Images 与诚实的未覆盖标记；12000 runes 上限
// 仍然作用在最新一轮上。
func TestLatestTurnKeepsMediaAndTextCap(t *testing.T) {
	body := `{"messages":[{"role":"system","content":"static policy text"},{"role":"user","content":[` +
		`{"type":"text","text":"describe the staging diagram"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}},` +
		`{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}},` +
		`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}]}]}`
	got := extractModerationInput(RequestInput{Body: []byte(body)})
	if got.Text != "describe the staging diagram" {
		t.Fatalf("moderation text = %q", got.Text)
	}
	if !slices.Equal(got.Images, []string{"data:image/png;base64,AAA"}) {
		t.Fatalf("images = %v, want the latest turn's image", got.Images)
	}
	if !slices.Contains(got.Uncovered, uncoveredAudio) || !slices.Contains(got.Uncovered, "file is not supported") {
		t.Fatalf("uncovered = %v, want the audio and file reasons from the latest turn", got.Uncovered)
	}

	long := `{"messages":[{"role":"user","content":"` + strings.Repeat("字", maxModerationInputRunes+5) + `"}]}`
	capped := extractModerationInput(RequestInput{Body: []byte(long)})
	if capped.Text != strings.Repeat("字", maxModerationInputRunes) {
		t.Fatalf("capped text = %d runes, want the %d-rune cap", len([]rune(capped.Text)), maxModerationInputRunes)
	}
	if !slices.Contains(capped.Uncovered, "text exceeds 12000 characters") {
		t.Fatalf("uncovered = %v, want the 12000-character reason", capped.Uncovered)
	}
}

// 决策样本按 UTF-8 符号边界截到 24KB：只去掉被预算切开的那个符号。
func TestDecisionSampleTruncatesOnRuneBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
		min  int
	}{
		{"aligned", chatSample(strings.Repeat("字", 30000)), MaxSampleBytes},
		{"split rune", chatSample("a" + strings.Repeat("字", 30000)), MaxSampleBytes - 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := decisionSample(RequestInput{Body: tc.body})
			if len(sample) > MaxSampleBytes || !utf8.Valid(sample) {
				t.Fatalf("sample = %d bytes (valid=%t), want a valid UTF-8 sample within %d bytes", len(sample), utf8.Valid(sample), MaxSampleBytes)
			}
			if len(sample) < tc.min {
				t.Fatalf("sample = %d bytes, want at least %d (only the split rune may be dropped)", len(sample), tc.min)
			}
		})
	}
}
