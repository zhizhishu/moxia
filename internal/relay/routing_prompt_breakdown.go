package relay

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/price"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

const (
	routingPromptMoreItems = 24
	routingPromptTurns     = 12
	routingMediaTokens     = 1200
)

var routingPromptKinds = []string{"system", "tools", "skills", "memory", "files", "results", "chat"}

// RoutingPromptItem is a categorical row: a validated tool identifier, a turn
// number, a media kind or "more"; prompt text, descriptions, arguments, ids and
// paths never appear here.
type RoutingPromptItem struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
	Tag    string `json:"tag,omitempty"`
	Count  int    `json:"n,omitempty"`
}
type RoutingPromptPart struct {
	Kind   string              `json:"kind"`
	Tokens int                 `json:"tokens"`
	Items  []RoutingPromptItem `json:"items,omitempty"`
}
type RoutingPrompt struct {
	Window         int                 `json:"window"`
	WindowSource   string              `json:"window_source"`
	UsageEstimated bool                `json:"usage_estimated,omitempty"`
	WindowModel    string              `json:"window_model"`
	MaxInput       int                 `json:"max_input,omitempty"`
	MaxOutput      int                 `json:"max_output,omitempty"`
	Tokens         int                 `json:"tokens"`
	Parts          []RoutingPromptPart `json:"parts"`
}

// Keep published prompts immutable. The content estimate does not change on retry.
func (p *RoutingPrompt) withWindow(name string, oneMillion bool) *RoutingPrompt {
	out := RoutingPrompt{Parts: []RoutingPromptPart{}}
	if p != nil {
		out = *p
	}
	limit, source := price.DisplayLimit(name)
	lower := strings.ToLower(name)
	if oneMillion && strings.Contains(lower, "claude") && !strings.Contains(lower, "haiku") {
		limit.Context, source = 1_000_000, "channel"
	}
	if limit.Context == 0 {
		limit.Context = estimateModelWindow(name)
	}
	out.Window, out.WindowModel, out.WindowSource = limit.Context, name, source
	out.MaxInput, out.MaxOutput = limit.Input, limit.Output
	return &out
}

func ModelContextWindow(modelName string) int {
	if limit, _ := price.DisplayLimit(modelName); limit.Context > 0 {
		return limit.Context
	}
	return estimateModelWindow(modelName)
}

// estimateModelWindow is only for IDs absent from the catalog and snapshot.
func estimateModelWindow(modelName string) int {
	m := strings.ToLower(strings.TrimSpace(modelName))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	switch {
	case strings.Contains(m, "claude") && strings.Contains(m, "1m"):
		return 1_000_000
	case strings.Contains(m, "gemini") && (strings.Contains(m, "2.5") || strings.Contains(m, "gemini-3") || strings.Contains(m, "gemini3")):
		return 1_048_576
	case strings.Contains(m, "gpt-6"):
		return 1_050_000
	case strings.Contains(m, "gpt-5"):
		_, version, _ := strings.Cut(m, "gpt-5.")
		version = strings.ReplaceAll(version, ":", "-") + "-"
		minor, _, _ := strings.Cut(version, "-")
		switch minor {
		case "4", "5", "6":
			if !strings.Contains(version, "-mini-") && !strings.Contains(version, "-nano-") {
				return 1_050_000
			}
		}
		return 400_000
	case strings.Contains(m, "gpt-4.1"):
		return 1_048_576
	case strings.Contains(m, "claude"), strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
		return 200_000
	case strings.Contains(m, "qwen"), strings.Contains(m, "qwq"):
		return 131_072
	default:
		return 128_000
	}
}

type routingPromptParts struct{ parts map[string]*RoutingPromptPart }

func (p *routingPromptParts) add(kind, name, tag string, tokens, count int) {
	if tokens <= 0 {
		return
	}
	part := p.parts[kind]
	if part == nil {
		part = &RoutingPromptPart{Kind: kind}
		p.parts[kind] = part
	}
	part.Tokens += tokens
	for i := range part.Items {
		if it := &part.Items[i]; it.Name == name && it.Tag == tag {
			it.Tokens += tokens
			it.Count += count
			return
		}
	}
	part.Items = append(part.Items, RoutingPromptItem{Name: name, Tokens: tokens, Tag: tag, Count: count})
}
func estimatePromptText(s string) int {
	ascii, wide := 0, 0
	for _, r := range s {
		if r < 0x80 {
			ascii++
		} else {
			wide++
		}
	}
	return (ascii+3)/4 + (wide+1)/2
}
func estimatePromptJSON(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	return (len(raw) + 3) / 4
}
func messagePlainText(m tmodel.Message) string {
	if m.Content.Content != nil {
		return *m.Content.Content
	}
	var b strings.Builder
	for _, part := range m.Content.MultipleContent {
		if part.Type == "text" && part.Text != nil {
			b.WriteString(*part.Text)
		}
	}
	return b.String()
}
func estimateChat(m tmodel.Message) int {
	total := estimatePromptText(messagePlainText(m))
	if m.ReasoningContent != nil {
		total += estimatePromptText(*m.ReasoningContent)
	}
	if m.Reasoning != nil {
		total += estimatePromptText(*m.Reasoning)
	}
	for _, call := range m.ToolCalls {
		total += estimatePromptText(call.Function.Arguments)
	}
	return total
}
func (p *routingPromptParts) addSystemText(text, label string) {
	tokens := estimatePromptText(text)
	if tokens == 0 {
		return
	}
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "<available_skills>"):
		p.add("skills", "available_skills", "skills", tokens, 0)
	case strings.Contains(lower, "<system-reminder>") || strings.Contains(lower, "claude.md") || strings.Contains(lower, "agents.md"):
		p.add("memory", "memory", "memory", tokens, 0)
	default:
		p.add("system", label, "system", tokens, 0)
	}
}
func cleanToolName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return "", false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return "", false
	}
	return name, true
}
func toolTag(name string) string {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "mcp__") || strings.HasPrefix(lower, "mcp_") {
		return "mcp"
	}
	return "tool"
}

type rawToolShape struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func rawToolIdentity(raw json.RawMessage) (string, int, bool) {
	var shape rawToolShape
	if len(raw) == 0 || json.Unmarshal(raw, &shape) != nil {
		return "", 0, false
	}
	name := shape.Name
	if name == "" {
		name = shape.Type
		if i := strings.LastIndexByte(name, '_'); i > 0 {
			if _, err := strconv.Atoi(name[i+1:]); err == nil {
				name = name[:i]
			}
		}
	}
	clean, ok := cleanToolName(name)
	if !ok {
		return "", 0, false
	}
	params := shape.Parameters
	if len(shape.InputSchema) > 0 {
		params = shape.InputSchema
	}
	return clean, estimatePromptText(clean) + estimatePromptText(shape.Description) + estimatePromptJSON(params), true
}
func addRoutingTools(p *routingPromptParts, req *tmodel.InternalLLMRequest) {
	seen := map[string]bool{}
	for _, tool := range req.Tools {
		name, ok := cleanToolName(tool.Function.Name)
		if ok {
			if !seen[name] {
				seen[name] = true
				tokens := estimatePromptText(name) + estimatePromptText(tool.Function.Description) + estimatePromptJSON(tool.Function.Parameters)
				p.add("tools", name, toolTag(name), tokens, 1)
			}
			continue
		}
		if name, tokens, ok := rawToolIdentity(tool.RawTool); ok && !seen[name] {
			seen[name] = true
			p.add("tools", name, toolTag(name), tokens, 1)
		}
	}
	for _, raw := range req.ResponsesToolsRaw {
		name, tokens, ok := rawToolIdentity(raw)
		if !ok {
			name, tokens = "tool", estimatePromptJSON(raw)
		}
		if !seen[name] {
			seen[name] = true
			p.add("tools", name, toolTag(name), tokens, 1)
		}
	}
}
func addMessageMedia(p *routingPromptParts, m tmodel.Message) {
	for _, part := range m.Content.MultipleContent {
		kind := ""
		switch part.Type {
		case "image_url", "image", "input_image":
			kind = "image"
		case "input_audio", "audio":
			kind = "audio"
		case "document":
			kind = "document"
		case "file", "input_file", "video":
			kind = "file"
		}
		if kind == "" {
			continue
		}
		tag := ""
		if kind == "image" {
			tag = "image"
		}
		p.add("files", kind, tag, routingMediaTokens, 1)
	}
	for range m.Images {
		p.add("files", "image", "image", routingMediaTokens, 1)
	}
	if m.Audio != nil {
		p.add("files", "audio", "", routingMediaTokens, 1)
	}
}
func toolResultName(m tmodel.Message, callNames map[string]string) string {
	if m.ToolCallName != nil {
		if name, ok := cleanToolName(*m.ToolCallName); ok {
			return name
		}
	}
	if m.ToolCallID != nil {
		if name, ok := callNames[strings.TrimSpace(*m.ToolCallID)]; ok {
			return name
		}
	}
	return "Tool result"
}
func capRoutingItems(items []RoutingPromptItem) []RoutingPromptItem {
	if len(items) <= routingPromptMoreItems {
		return items
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Tokens != items[j].Tokens {
			return items[i].Tokens > items[j].Tokens
		}
		return items[i].Name < items[j].Name
	})
	restTokens := 0
	for _, item := range items[routingPromptMoreItems:] {
		restTokens += item.Tokens
	}
	out := append([]RoutingPromptItem(nil), items[:routingPromptMoreItems]...)
	return append(out, RoutingPromptItem{Name: "more", Tokens: restTokens, Tag: "more", Count: len(items) - routingPromptMoreItems})
}

// BuildRoutingPrompt estimates a request's prompt without reading or emitting
// prompt text: ASCII is ~4 bytes/token, other runes ~2 bytes/token and media a
// fixed conservative cost. It never mutates req and returns nil for nil.
func BuildRoutingPrompt(req *tmodel.InternalLLMRequest, modelName string) *RoutingPrompt {
	if req == nil {
		return nil
	}
	p := &routingPromptParts{parts: map[string]*RoutingPromptPart{}}
	instructions := ""
	if req.ResponsesInstructions != nil {
		instructions = *req.ResponsesInstructions
	}
	if instructions != "" {
		p.addSystemText(instructions, "instructions")
	}
	addRoutingTools(p, req)
	callNames := map[string]string{}
	turns := []int{}
	turn := 0
	for _, m := range req.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if (role == "system" || role == "developer") && instructions != "" && strings.TrimSpace(messagePlainText(m)) == strings.TrimSpace(instructions) {
			continue
		}
		addMessageMedia(p, m)
		switch role {
		case "system", "developer":
			p.addSystemText(messagePlainText(m), "system")
		case "tool":
			if tokens := estimatePromptText(messagePlainText(m)); tokens > 0 {
				name := toolResultName(m, callNames)
				p.add("results", name, toolTag(name), tokens, 1)
			}
		default:
			for _, call := range m.ToolCalls {
				if name, ok := cleanToolName(call.Function.Name); ok && strings.TrimSpace(call.ID) != "" {
					callNames[strings.TrimSpace(call.ID)] = name
				}
			}
			for _, part := range m.Content.MultipleContent {
				if strings.Contains(part.Type, "tool_result") && part.Text != nil {
					if tokens := estimatePromptText(*part.Text); tokens > 0 {
						name := toolResultName(m, callNames)
						p.add("results", name, toolTag(name), tokens, 1)
					}
				}
			}
			if role == "user" {
				turn++
			}
			if turn == 0 {
				turn = 1
			}
			if tokens := estimateChat(m); tokens > 0 {
				for len(turns) < turn {
					turns = append(turns, 0)
				}
				turns[turn-1] += tokens
			}
		}
	}
	start := 0
	if len(turns) > routingPromptTurns {
		start = len(turns) - routingPromptTurns
	}
	olderTokens, olderTurns := 0, 0
	for _, tokens := range turns[:start] {
		if tokens > 0 {
			olderTokens += tokens
			olderTurns++
		}
	}
	p.add("chat", "earlier", "more", olderTokens, olderTurns)
	for i := start; i < len(turns); i++ {
		if turns[i] > 0 {
			p.add("chat", strconv.Itoa(i+1), "turn", turns[i], 0)
		}
	}
	out := (&RoutingPrompt{Parts: []RoutingPromptPart{}}).withWindow(modelName, false)
	for _, kind := range routingPromptKinds {
		part := p.parts[kind]
		if part == nil || part.Tokens <= 0 {
			continue
		}
		part.Items = capRoutingItems(part.Items)
		out.Tokens += part.Tokens
		out.Parts = append(out.Parts, *part)
	}
	return out
}

// RefreshRoutingWindow follows serial attempts, never the last racer merely
// because it started last. A confirmed served model wins at completion.
func (trace *RoutingTrace) RefreshRoutingWindow() {
	name, channelID := trace.Model, 0
	for i := len(trace.Tries) - 1; i >= 0; i-- {
		try := trace.Tries[i]
		if try.Status == "skipped" {
			continue
		}
		if try.RaceMode && try.Status != "success" {
			if trace.Status == "success" {
				continue
			}
			break
		}
		if try.UpstreamModel != "" {
			name = try.UpstreamModel
		}
		channelID = try.ChannelID
		break
	}
	if trace.Status == "success" && trace.ServedModel != "" {
		name = trace.ServedModel
	}
	oneMillion := false
	for _, c := range trace.Candidates {
		if c.ChannelID == channelID {
			oneMillion = c.context1M
			break
		}
	}
	trace.Prompt = trace.Prompt.withWindow(name, oneMillion)
}

// RoutingSessionKey excludes caller IDs, installation IDs and sticky-key fallbacks.
func RoutingSessionKey(key, source string) string {
	s := strings.ToLower(source)
	if strings.Contains(s, "session") || strings.Contains(s, "thread") || strings.Contains(s, "conversation") || s == "client_metadata:"+codexMetadataWindowID {
		return key
	}
	return ""
}
