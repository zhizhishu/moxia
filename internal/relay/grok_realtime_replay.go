package relay

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
)

// grokRealtimeEvent 只解析计费、业务终态和政策拒绝归因需要的字段。
type grokRealtimeEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Audio    string `json:"audio"`
	Response *struct {
		// Status 是那一次回复的终态（response.done/failed 带）：completed / failed /
		// cancelled / incomplete。缺省（老上游只发 {"type":"response.done"}）按 completed 算。
		ID            string             `json:"id"`
		Status        string             `json:"status"`
		Usage         *grokRealtimeUsage `json:"usage"`
		Error         json.RawMessage    `json:"error"`
		StatusDetails json.RawMessage    `json:"status_details"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

// realtimeSessionFingerprintKeys 是计入重放指纹的会话配置键白名单（Fusion 18:26 点名
// instructions、tools，19:25 补 modalities；tool_choice 影响是否真正调工具，同属内容语义）。
// voice/温度这类呈现层或采样层配置不进指纹——政策拒绝裁定的是内容语义，
// 换个音色重发仍是同一请求（round 3 验收口径）。
var realtimeSessionFingerprintKeys = []string{"instructions", "tools", "tool_choice", "modalities"}

// realtimeSessionDeepMerge 把一次 session.update 的部分字段并入累计会话状态：
// session.update 是部分更新（SWE-2 19:25），没提到的键保持原值——
// 分两次 update 不丢前次的 instructions。map 递归合并，其余类型（数组/标量）整体替换。
// 显式 JSON null 是"复位这个键"而不是"把这个键设成空值"：按删除处理，state 里
// 不留该键（嵌套 map 同理），指纹也就不带 "key":null——"先设 instructions 再
// update 成 null"与从未设过等价。嵌套 map 被 null 删光时父键一并摘掉：空对象
// "tools":{} 与"从未设置"不等价，留着它会让指纹多一个含义不同的空壳。
func realtimeSessionDeepMerge(state, update map[string]any) {
	for key, value := range update {
		if value == nil {
			delete(state, key)
			continue
		}
		if valueMap, ok := value.(map[string]any); ok {
			stateMap, ok := state[key].(map[string]any)
			if !ok {
				// 之前没有 map 或类型不同：从空 map 起递归，这样这层里显式的 null
				// 同样被丢弃，不会借整体替换把 "key":null 带进指纹。
				stateMap = map[string]any{}
			}
			realtimeSessionDeepMerge(stateMap, valueMap)
			// 递归后这层被删光（嵌套键全是 null）= 这个父键从没设过：整键摘掉，
			// 不留空 map。还有兄弟键时照常写回，父键保留。
			if len(stateMap) == 0 {
				delete(state, key)
				continue
			}
			state[key] = stateMap
			continue
		}
		state[key] = value
	}
}

// realtimeSessionCanonical 把累计会话状态里白名单键规范化成稳定字节序：
// Go 的 json.Marshal 对 map 键排序，嵌套结构同序——同一配置恒定同一字节串。
// 白名单键一个都没有时返回 nil（指纹退回纯内容口径）。
func realtimeSessionCanonical(state map[string]any) []byte {
	if len(state) == 0 {
		return nil
	}
	picked := map[string]any{}
	for _, key := range realtimeSessionFingerprintKeys {
		if value, ok := state[key]; ok {
			picked[key] = value
		}
	}
	if len(picked) == 0 {
		return nil
	}
	canonical, err := json.Marshal(picked)
	if err != nil {
		return nil
	}
	return canonical
}

// realtimePolicyReplayRound accepts only self-contained response.create events.
// Session updates and fragments do not contribute to the digest; neither does
// the client event ID, which is used only to correlate a refusal.
// round 4（Fusion 18:26）：轮次指纹 = 当前生效会话配置（instructions/tools 等，
// 规范化顺序）+ 本轮完整有序内容——同一轮在不同会话上下文不再是同一请求。
func realtimePolicyReplayRound(msg []byte, userID, apiKeyID int, sessionConfig []byte) (string, string, *policyReplayPlan) {
	var event struct {
		Type     string          `json:"type"`
		EventID  json.RawMessage `json:"event_id"`
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(msg, &event) != nil {
		return "", "", nil
	}
	var eventID string
	if json.Unmarshal(event.EventID, &eventID) != nil || len(eventID) > 256 {
		eventID = ""
	}
	if event.Type != "response.create" {
		return event.Type, eventID, nil
	}
	var round struct {
		Conversation string `json:"conversation"`
		Input        []struct {
			Type string `json:"type"`
		} `json:"input"`
	}
	if json.Unmarshal(event.Response, &round) != nil || round.Conversation != "none" || len(round.Input) == 0 {
		return event.Type, eventID, nil
	}
	for _, item := range round.Input {
		if item.Type == "" || item.Type == "item_reference" {
			return event.Type, eventID, nil
		}
	}
	plan := loadPolicyReplayPlan(userID, apiKeyID, "application/json", event.Response)
	if plan != nil && len(sessionConfig) > 0 {
		// 会话配置进指纹：sha256(内容指纹 || 规范化会话配置)，两部分都是定长/规范化字节，
		// 无拼接歧义。无会话配置（还没收过 session.update）按原内容指纹，行为不回归。
		folded := sha256.Sum256(append(append([]byte{}, plan.digest[:]...), sessionConfig...))
		plan.digest = folded
	}
	return event.Type, eventID, plan
}

type realtimeReplayRound struct {
	eventID    string
	responseID string
	plan       *policyReplayPlan
}

// realtimeReplayRounds is shared by the two pumps. Retain ID tombstones so a
// duplicate terminal or reused ID cannot be attributed to a later response.
type realtimeReplayRounds struct {
	mu              sync.Mutex
	clientEvents    map[string]*realtimeReplayRound
	serverResponses map[string]*realtimeReplayRound
	pending         map[*realtimeReplayRound]struct{}
	implicitUnsafe  bool
}

const realtimeReplayIDLimit = 1024

func newRealtimeReplayRounds() *realtimeReplayRounds {
	return &realtimeReplayRounds{
		clientEvents:    make(map[string]*realtimeReplayRound),
		serverResponses: make(map[string]*realtimeReplayRound),
		pending:         make(map[*realtimeReplayRound]struct{}),
	}
}

func (r *realtimeReplayRounds) sent(eventType, eventID string, plan *policyReplayPlan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Audio may trigger a response via server VAD without a response.create.
	switch eventType {
	case "binary", "input_audio_buffer.append", "input_audio_buffer.commit":
		r.implicitUnsafe = true
	}
	var round *realtimeReplayRound
	if eventType == "response.create" {
		round = &realtimeReplayRound{eventID: eventID, plan: plan}
		if len(r.pending) < realtimeReplayIDLimit {
			r.pending[round] = struct{}{}
		} else {
			r.implicitUnsafe = true
		}
	}
	if eventID != "" {
		if _, used := r.clientEvents[eventID]; used {
			r.clientEvents[eventID] = nil
		} else if len(r.clientEvents) < realtimeReplayIDLimit {
			r.clientEvents[eventID] = round
		}
	}
}

func (r *realtimeReplayRounds) upstream(ev *grokRealtimeEvent, terminal grokRealtimeResponseTerminal) (*policyReplayPlan, json.RawMessage) {
	if ev.Type != "error" && ev.Type != "response.created" && terminal == grokRealtimeResponseNone {
		return nil, nil
	}
	detail := ev.Error
	responseID := ""
	if ev.Response != nil {
		responseID = ev.Response.ID
		if ev.Type == "response.failed" {
			var status struct {
				Error json.RawMessage `json:"error"`
			}
			_ = json.Unmarshal(ev.Response.StatusDetails, &status)
			if len(status.Error) != 0 && string(status.Error) != "null" {
				detail = status.Error
			} else if len(ev.Response.Error) != 0 && string(ev.Response.Error) != "null" {
				detail = ev.Response.Error
			}
		}
	}
	eventRef := func(raw json.RawMessage) string {
		var ref struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(raw, &ref) != nil {
			return ""
		}
		return ref.EventID
	}
	eventID, rootEventID := eventRef(detail), eventRef(ev.Error)
	if eventID != "" && rootEventID != "" && eventID != rootEventID {
		return nil, nil
	}
	if eventID == "" {
		eventID = rootEventID
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	var round *realtimeReplayRound
	byResponse, seen := r.serverResponses[responseID]
	switch {
	case eventID != "":
		round = r.clientEvents[eventID]
		if (seen && byResponse != round) || (round != nil && responseID != "" && round.responseID != "" && round.responseID != responseID) {
			return nil, nil
		}
	case ev.Type == "error":
		return nil, nil // An unqualified error may be about a non-business frame.
	case seen:
		round = byResponse
	case !r.implicitUnsafe && len(r.pending) == 1 && (responseID != "" || ev.Type != "response.created"):
		// Only a sole unbound round can be inferred without an explicit link.
		for candidate := range r.pending {
			if candidate.responseID == "" {
				round = candidate
			}
		}
	}
	if responseID != "" && !seen && (ev.Type != "response.created" || round != nil) {
		if len(responseID) <= 256 && len(r.serverResponses) < realtimeReplayIDLimit {
			r.serverResponses[responseID] = round
		} else {
			r.implicitUnsafe = true
		}
	}
	if round == nil {
		if !seen && eventID == "" && (len(r.pending) != 0 || ev.Type == "response.created") {
			// Future unqualified events could refer to this unknown response.
			r.implicitUnsafe = true
		}
		return nil, nil
	}
	if ev.Type == "response.created" {
		if responseID != "" {
			round.responseID = responseID
		}
		return nil, nil
	}
	delete(r.pending, round)
	if r.clientEvents[round.eventID] == round {
		r.clientEvents[round.eventID] = nil
	}
	if responseID != "" && r.serverResponses[responseID] == round {
		r.serverResponses[responseID] = nil
	}
	if round.responseID != "" && r.serverResponses[round.responseID] == round {
		r.serverResponses[round.responseID] = nil
	}
	if ev.Type == "error" || ev.Type == "response.failed" {
		return round.plan, detail
	}
	return nil, nil
}

// grokRealtimeResponseTerminalOf 把一条事件翻译成「那次回复的业务终态」（不是终态事件就返回 none）。
// 它是实时会话成功口径的唯一入口（见 grokRealtimeResponseTerminal / requestLimitSuccessTerminal）。
func grokRealtimeResponseTerminalOf(ev *grokRealtimeEvent) grokRealtimeResponseTerminal {
	if ev == nil {
		return grokRealtimeResponseNone
	}
	switch ev.Type {
	case "response.done":
		// response.done 是「这一次回复结束」的帧，它自己的 status 才是结论：
		// 缺省或 completed = 真的跑完了；failed / cancelled / incomplete 都不算。
		status := ""
		if ev.Response != nil {
			status = strings.ToLower(strings.TrimSpace(ev.Response.Status))
		}
		switch status {
		case "", "completed":
			return grokRealtimeResponseCompleted
		default:
			return grokRealtimeResponseUnsuccessful
		}
	case "response.failed", "response.cancelled", "response.incomplete":
		// 有些实现（xAI / responses 兼容层）不靠 response.done 的 status 传达结论，
		// 而是直接发一条单独的终态帧。
		return grokRealtimeResponseUnsuccessful
	default:
		return grokRealtimeResponseNone
	}
}
