package relay

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// RoutingCandidate is one ordered candidate the router considered for a request.
// The first seven fields are identity/routing facts and always serialize, even
// when zero: a zero priority or type is still an observed value.
type RoutingCandidate struct {
	ChannelID       int    `json:"channel_id"`
	ChannelName     string `json:"channel_name"`
	ChannelType     int    `json:"channel_type"`
	UpstreamModel   string `json:"upstream_model"`
	Priority        int    `json:"priority"`
	ChannelPriority int    `json:"channel_priority"`
	Weight          int    `json:"weight"`
	Sticky          bool   `json:"sticky,omitempty"`
	Tripped         bool   `json:"tripped,omitempty"`
	CooldownMs      int64  `json:"cooldown_ms,omitempty"`
	CooldownUntil   string `json:"cooldown_until,omitempty"`
	AvailableKeys   int    `json:"available_keys,omitempty"`
	context1M       bool
	SkipReason      string `json:"skip_reason,omitempty"`
}

// RoutingTry is one real upstream attempt (serial, race wave, or gate-skip) in
// request order. Round/ChannelID/ChannelName/UpstreamModel/StartedAt/Done and
// Status always serialize; the rest are optional observations.
type RoutingTry struct {
	Round         int    `json:"round"`
	ChannelID     int    `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	ChannelType   int    `json:"channel_type,omitempty"`
	UpstreamModel string `json:"upstream_model"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at,omitempty"`
	Done          bool   `json:"done"`
	Status        string `json:"status"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	ErrorMsg      string `json:"error_msg,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	TTFTMs        int64  `json:"ttft_ms,omitempty"`
	CooldownSec   int    `json:"cooldown_sec,omitempty"`
	RaceMode      bool   `json:"race_mode,omitempty"`
	Sticky        bool   `json:"sticky,omitempty"`
}

// RoutingTrace is the live, request-scoped routing view. It carries only
// routing metadata and sanitized error summaries: no keys, auth headers, raw
// queries, or session credentials may ever be added here.
type RoutingTrace struct {
	ID              uint64             `json:"id"`
	Seq             uint64             `json:"seq"`
	StartedAt       string             `json:"started_at"`
	FinishedAt      string             `json:"finished_at,omitempty"`
	Done            bool               `json:"done"`
	Status          string             `json:"status"`
	HTTPStatus      int                `json:"http_status,omitempty"`
	Error           string             `json:"error,omitempty"`
	Hydrated        bool               `json:"hydrated,omitempty"`
	UserID          int                `json:"user_id"`
	UserName        string             `json:"user_name,omitempty"`
	APIKeyID        int                `json:"api_key_id,omitempty"`
	APIKeyName      string             `json:"api_key_name,omitempty"`
	ClientLabel     string             `json:"client_label"`
	ClientIP        string             `json:"client_ip,omitempty"`
	Endpoint        string             `json:"endpoint"`
	SessionKey      string             `json:"session_key,omitempty"`
	Model           string             `json:"model"`
	ReasoningEffort string             `json:"reasoning_effort,omitempty"`
	AccessPlanName  string             `json:"access_plan_name,omitempty"`
	GroupName       string             `json:"group_name,omitempty"`
	RouteMode       string             `json:"route_mode,omitempty"`
	StickyEnabled   bool               `json:"sticky_enabled,omitempty"`
	StickyHit       bool               `json:"sticky_hit,omitempty"`
	Candidates      []RoutingCandidate `json:"candidates"`
	Tries           []RoutingTry       `json:"tries"`
	BytesSent       int64              `json:"bytes_sent,omitempty"`
	ContentAt       int64              `json:"content_at,omitempty"`
	EstOutputTokens int                `json:"est_output_tokens,omitempty"`
	TTFTMs          int64              `json:"ttft_ms,omitempty"`
	TotalMs         int64              `json:"total_ms,omitempty"`
	GatewayMs       int64              `json:"gateway_ms,omitempty"`
	UpstreamMs      int64              `json:"upstream_ms,omitempty"`
	PromptTokens    int                `json:"prompt_tokens,omitempty"`
	Rerouted        bool               `json:"rerouted"`
	InputTokens     int                `json:"input_tokens,omitempty"`
	OutputTokens    int                `json:"output_tokens,omitempty"`
	CacheReadTokens int                `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int               `json:"cache_write_tokens,omitempty"`
	Cost            float64            `json:"cost,omitempty"`
	ServedModel     string             `json:"served_model,omitempty"`
	Prompt          *RoutingPrompt     `json:"prompt,omitempty"`
}
type RoutingSummary struct {
	Total    int `json:"total"`
	Rerouted int `json:"rerouted"`
	Errors   int `json:"errors"`
}
type RoutingUserSeen struct {
	UserID       int    `json:"user_id"`
	UserName     string `json:"user_name"`
	RequestCount int    `json:"request_count"`
}
type RoutingSnapshot struct {
	ServerTimeMs int64             `json:"server_time_ms"`
	GatewayLabel string            `json:"gateway_label"`
	Routes       []RoutingTrace    `json:"routes"`
	Summary      RoutingSummary    `json:"summary"`
	UsersSeen    []RoutingUserSeen `json:"users_seen"`
}

const (
	routingTraceLimit            = 120
	routingTraceProgressInterval = 350 * time.Millisecond
	routingTraceSubscriberBuffer = 64
	routingTraceBytesPerToken    = 4
)

// routingTraceStore keeps in-flight and recently finished traces by request ID.
// Traces are mutated only under the write lock, so subscribers always receive a
// detached copy and never observe a half-written slice.
type routingTraceStore struct {
	mu          sync.RWMutex
	traces      map[uint64]*RoutingTrace
	watchers    map[chan RoutingTrace]struct{}
	progressAt  map[uint64]time.Time
}

var routingTraceState = &routingTraceStore{
	traces:     make(map[uint64]*RoutingTrace),
	watchers:   make(map[chan RoutingTrace]struct{}),
	progressAt: make(map[uint64]time.Time),
}

// ResetRoutingTraceForTest clears every trace, subscriber, and throttle mark.
func ResetRoutingTraceForTest() {
	s := routingTraceState
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.watchers {
		close(ch)
	}
	s.traces = make(map[uint64]*RoutingTrace)
	s.watchers = make(map[chan RoutingTrace]struct{})
	s.progressAt = make(map[uint64]time.Time)
}

func formatRoutingTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func cloneRoutingTrace(t *RoutingTrace) RoutingTrace {
	cp := *t
	cp.Rerouted = t.HasReroute()
	cp.Candidates = append([]RoutingCandidate{}, t.Candidates...)
	cp.Tries = append([]RoutingTry{}, t.Tries...)
	return cp
}

func (s *routingTraceStore) publishLocked(t *RoutingTrace) {
	t.Seq++
	for ch := range s.watchers {
		cp := cloneRoutingTrace(t)
		select {
		case ch <- cp:
		default:
		}
	}
}

func (s *routingTraceStore) insert(t *RoutingTrace) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces[t.ID] = t
	s.publishLocked(t)
	s.evictLocked()
}

// evictLocked keeps at most routingTraceLimit traces by deleting the lowest-ID
// completed ones. Running traces are never dropped: a burst of in-flight
// requests may temporarily exceed the cap, and finish compacts it afterwards.
func (s *routingTraceStore) evictLocked() {
	for len(s.traces) > routingTraceLimit {
		var (
			lowestID uint64
			found    bool
		)
		for id, trace := range s.traces {
			if !trace.Done {
				continue
			}
			if !found || id < lowestID {
				lowestID, found = id, true
			}
		}
		if !found {
			return
		}
		delete(s.traces, lowestID)
		delete(s.progressAt, lowestID)
	}
}

// GetRoutingSnapshot returns detached traces newest-first. userID <= 0 is the
// global view; a positive value restricts routes and the summary to that user.
// UsersSeen stays global in both modes and is sorted by request count desc,
// then user ID asc.
func GetRoutingSnapshot(userID int, limit int) RoutingSnapshot {
	s := routingTraceState
	s.mu.RLock()
	users := make(map[int]*RoutingUserSeen)
	latest := make(map[int]uint64)
	for _, trace := range s.traces {
		if trace.UserID <= 0 {
			continue
		}
		seen := users[trace.UserID]
		if seen == nil {
			seen = &RoutingUserSeen{UserID: trace.UserID}
			users[trace.UserID] = seen
		}
		if trace.ID >= latest[trace.UserID] {
			latest[trace.UserID] = trace.ID
			seen.UserName = trace.UserName
		}
		seen.RequestCount++
	}
	routes := make([]RoutingTrace, 0, len(s.traces))
	for _, trace := range s.traces {
		if userID > 0 && trace.UserID != userID {
			continue
		}
		routes = append(routes, cloneRoutingTrace(trace))
	}
	s.mu.RUnlock()

	summary := RoutingSummary{Total: len(routes)}
	for i := range routes {
		if routes[i].Rerouted {
			summary.Rerouted++
		}
		if routes[i].Done && routes[i].Status != "success" && routes[i].Status != "canceled" {
			summary.Errors++
		}
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].ID > routes[j].ID })
	if limit > 0 && len(routes) > limit {
		routes = routes[:limit]
	}

	usersSeen := make([]RoutingUserSeen, 0, len(users))
	for _, seen := range users {
		usersSeen = append(usersSeen, *seen)
	}
	sort.Slice(usersSeen, func(i, j int) bool {
		if usersSeen[i].RequestCount != usersSeen[j].RequestCount {
			return usersSeen[i].RequestCount > usersSeen[j].RequestCount
		}
		return usersSeen[i].UserID < usersSeen[j].UserID
	})

	return RoutingSnapshot{
		ServerTimeMs: time.Now().UnixMilli(),
		GatewayLabel: model.BrandDisplayName,
		Routes:       routes,
		Summary:      summary,
		UsersSeen:    usersSeen,
	}
}

func (trace *RoutingTrace) HasReroute() bool {
	first := 0
	for _, try := range trace.Tries {
		if try.ChannelID <= 0 || try.Status == "skipped" { continue }
		if first != 0 && try.ChannelID != first { return true }
		first = try.ChannelID
	}
	return false
}

// SubscribeRoutingTrace registers a non-blocking live-trace subscriber. The
// channel is closed by UnsubscribeRoutingTrace (directly or when ctx ends).
func SubscribeRoutingTrace(ctx context.Context) <-chan RoutingTrace {
	ch := make(chan RoutingTrace, routingTraceSubscriberBuffer)
	s := routingTraceState
	s.mu.Lock()
	s.watchers[ch] = struct{}{}
	s.mu.Unlock()
	if ctx != nil {
		context.AfterFunc(ctx, func() { UnsubscribeRoutingTrace(ch) })
	}
	return ch
}

// UnsubscribeRoutingTrace removes and closes a subscriber exactly once. Closing
// under the store's write lock cannot race a broadcast, which holds a read lock.
func UnsubscribeRoutingTrace(ch <-chan RoutingTrace) {
	s := routingTraceState
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.watchers {
		if (<-chan RoutingTrace)(key) == ch {
			delete(s.watchers, key)
			close(key)
			return
		}
	}
}

// ReportRoutingStreamProgress accumulates delivered bytes and first-content
// timing for a running trace. Updates are throttled to one broadcast per 350ms;
// a terminal trace always broadcasts so the final byte count cannot be lost.
func ReportRoutingStreamProgress(reqID uint64, deltaBytes int64, ttftMs int64) {
	s := routingTraceState
	s.mu.Lock()
	defer s.mu.Unlock()
	trace := s.traces[reqID]
	if trace == nil {
		return
	}
	now := time.Now()
	if deltaBytes > 0 {
		trace.BytesSent += deltaBytes
		trace.EstOutputTokens = int(trace.BytesSent / routingTraceBytesPerToken)
		trace.ContentAt = now.UnixMilli()
	}
	if ttftMs > 0 {
		trace.TTFTMs = ttftMs
		if trace.ContentAt == 0 {
			trace.ContentAt = now.UnixMilli()
		}
	}
	if !trace.Done && now.Sub(s.progressAt[reqID]) < routingTraceProgressInterval {
		return
	}
	s.progressAt[reqID] = now
	s.publishLocked(trace)
}

func routingRouteModeName(mode model.GroupMode) string {
	switch mode {
	case model.GroupModeSpread:
		return "spread"
	case model.GroupModeFillFirst:
		return "fill_first"
	case model.GroupModeSpreadTiered:
		return "spread_tiered"
	default:
		return ""
	}
}

// routingCandidatesFromItems preserves the iterator's order exactly and adds
// only observable channel/runtime facts. A nil resolver still keeps the
// candidate row (ID/model/priority), so a missing cache entry never hides it.
func routingCandidatesFromItems(items []model.GroupItem, stickyIndex int, resolve func(int) *model.Channel) []RoutingCandidate {
	candidates := make([]RoutingCandidate, 0, len(items))
	now := time.Now()
	for i, item := range items {
		candidate := RoutingCandidate{
			ChannelID:       item.ChannelID,
			UpstreamModel:   item.ModelName,
			Priority:        item.Priority,
			ChannelPriority: item.ChannelPriority,
			Weight:          item.Weight,
			Sticky:          stickyIndex >= 0 && i == stickyIndex,
		}
		if resolve != nil {
			if channel := resolve(item.ChannelID); channel != nil {
				candidate.ChannelName = channel.Name
				candidate.context1M = channel.AnthropicContext1M
				candidate.ChannelType = int(channel.Type)
				candidate.AvailableKeys = len(channel.GetAvailableChannelKeys())
			}
		}
		runtime := balancer.SnapshotKeyRuntime(item.ChannelID, 0, item.ModelName)
		candidate.Tripped = runtime.CircuitTripped
		candidate.CooldownMs = runtime.CooldownRemainingMs
		if runtime.CircuitRemainingMs > candidate.CooldownMs {
			candidate.CooldownMs = runtime.CircuitRemainingMs
		}
		if candidate.CooldownMs > 0 {
			candidate.CooldownUntil = now.Add(time.Duration(candidate.CooldownMs) * time.Millisecond).UTC().Format(time.RFC3339)
		}
		if runtime.AvailableKeyCount > candidate.AvailableKeys {
			candidate.AvailableKeys = runtime.AvailableKeyCount
		}
		candidates = append(candidates, candidate)
	}
	return candidates
}

// ParseClientLabel maps a User-Agent to the stable label shown in the routing
// snapshot; unknown or empty agents are plain API clients and only the label leaves.
func ParseClientLabel(userAgent string) string {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	switch {
	case strings.Contains(ua, "claude-cli"), strings.Contains(ua, "claude-code"):
		return "Claude Code"
	case strings.Contains(ua, "codex_cli_rs"), strings.Contains(ua, "codex"):
		return "Codex"
	case strings.Contains(ua, "cursor"):
		return "Cursor"
	case strings.Contains(ua, "opencode"), strings.Contains(ua, "open-code"):
		return "OpenCode"
	case strings.Contains(ua, "cherry studio"), strings.Contains(ua, "cherrystudio"):
		return "Cherry Studio"
	case strings.Contains(ua, "roo code"), strings.Contains(ua, "roo-code"), strings.Contains(ua, "roocode"):
		return "Roo Code"
	case strings.Contains(ua, "cline"):
		return "Cline"
	case strings.Contains(ua, "antigravity"):
		return "Antigravity"
	case strings.Contains(ua, "geminicli"), strings.Contains(ua, "gemini-cli"):
		return "Gemini CLI"
	case strings.Contains(ua, "windsurf"):
		return "Windsurf"
	case strings.Contains(ua, "kilo-code"), strings.Contains(ua, "kilocode"):
		return "Kilo Code"
	case strings.Contains(ua, "openclaw"):
		return "OpenClaw"
	case strings.Contains(ua, "lobechat"), strings.Contains(ua, "lobe-chat"):
		return "LobeChat"
	case strings.Contains(ua, "copilot"):
		return "GitHub Copilot"
	case hasClientToken(ua, "zed"):
		return "Zed"
	case hasClientToken(ua, "amp"):
		return "Amp"
	case hasClientToken(ua, "goose"):
		return "Goose"
	case hasClientToken(ua, "qoder"):
		return "Qoder"
	case hasClientToken(ua, "continue"):
		return "Continue"
	case strings.Contains(ua, "chatbox"):
		return "ChatBox"
	case strings.Contains(ua, "nextchat"):
		return "NextChat"
	case strings.Contains(ua, "postman"):
		return "Postman"
	case strings.Contains(ua, "apifox"):
		return "Apifox"
	case hasClientToken(ua, "trae"):
		return "Trae"
	case hasClientToken(ua, "kiro"):
		return "Kiro"
	case strings.Contains(ua, "vscode"), hasClientToken(ua, "code"):
		return "VS Code"
	case strings.Contains(ua, "curl/"):
		return "curl"
	case strings.Contains(ua, "python-httpx"), strings.Contains(ua, "python-requests"), strings.Contains(ua, "aiohttp"), hasClientToken(ua, "python"):
		return "Python"
	case strings.Contains(ua, "node-fetch"), strings.Contains(ua, "undici"), strings.Contains(ua, "axios/"), hasClientToken(ua, "node"):
		return "Node.js"
	case strings.Contains(ua, "go-http-client"):
		return "Go"
	case strings.Contains(ua, "mozilla/"):
		return "Browser"
	default:
		return "API"
	}
}

// hasClientToken reports whether the lowercase agent carries token as a whole product
// name: both ends must fall on a boundary, so "zed" fits "Zed/0.180" and "(Zed)", not "Zeditor".
func hasClientToken(ua, token string) bool {
	for offset := 0; ; {
		idx := strings.Index(ua[offset:], token)
		if idx < 0 {
			return false
		}
		idx += offset
		end := idx + len(token)
		if (idx == 0 || !isClientTokenByte(ua[idx-1])) && (end == len(ua) || !isClientTokenByte(ua[end])) {
			return true
		}
		offset = idx + 1
	}
}

func isClientTokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}
