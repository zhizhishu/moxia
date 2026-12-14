package relay

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrRunningRequestNotFound = errors.New("running request not found")
	ErrRunningRequestConflict = errors.New("running request state conflict")
	errRunningRequestRescue   = errors.New("running request transferred to automatic rescue")
)

// RequestState 保存单个请求的实时状态，用于 SSE 推送"调用中"日志。
// 仅在内存维护，不写数据库（终态仍由 op.RelayLogAdd 写 DB 审计日志）。
type RequestState struct {
	ID        uint64    `json:"id"`
	Status    string    `json:"status"` // "running" | "success" | "failed" | "canceled"
	StartedAt time.Time `json:"started_at"`
	Model     string    `json:"model"`
	Endpoint  string    `json:"endpoint"`
	// user_id/api_key_id 序列化给前端：日志页「实时」标签要按用户/Key 筛选在途请求
	// （fix-ui1127a）。非管理员本来只能看到自己的行（SSE 按归属过滤），管理员看全局
	// 也本就有权知道是谁的——这不是新的暴露面。
	UserID   int `json:"user_id,omitempty"`
	APIKeyID int `json:"api_key_id,omitempty"`
	// user_name/api_key_name 只是**名字**：鉴权中间件把 owner.Username / apiKey.Name 放进
	// gin 上下文，这里原样带上给「实时」标签显示「用户名 · Key 名」。空名 omitempty 不出字段。
	// 🔴 原始 API Key、认证头、任何凭据都不进这条链路：本结构没有、也不许新增存凭据的字段。
	UserName   string `json:"user_name,omitempty"`
	APIKeyName string `json:"api_key_name,omitempty"`
	// RequestUserAgent/ClientLabel 是调用端识别：UA 与日志同口径（512 rune 截断），
	// 标签由 ParseClientLabel 在构造时一次性解析。纯观测字段，不参与路由/计费/出站请求。
	RequestUserAgent string `json:"request_user_agent,omitempty"`
	ClientLabel      string `json:"client_label,omitempty"`

	// 救援干预关联
	InterventionID string `json:"intervention_id,omitempty"`

	// 取消控制（服务端未序列化）
	cancel            context.CancelFunc `json:"-"`
	cancelCanceled    bool               `json:"-"`
	attemptCancel     context.CancelFunc `json:"-"`
	rescueRequested   bool               `json:"-"`
	businessCommitted bool               `json:"-"`
	Rescuable         bool               `json:"rescuable"`

	// 当前轮次信息
	Round         int    `json:"round"`
	TargetChannel string `json:"target_channel,omitempty"`
	TargetModel   string `json:"target_model,omitempty"`
	Sending       bool   `json:"sending"` // 当前轮次是否正在发送请求
	Error         string `json:"error,omitempty"`

	// 终态信息
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	TotalLatency int64      `json:"total_latency_ms,omitempty"` // 毫秒

	// 全部尝试记录（供前端详情展开）
	Attempts []AttemptSnapshot `json:"attempts,omitempty"`
}

// AttemptSnapshot 单次渠道尝试的快照（轻量级，不含完整 body）
type AttemptSnapshot struct {
	Round         int    `json:"round"`
	ChannelName   string `json:"channel_name"`
	UpstreamModel string `json:"upstream_model,omitempty"`
	Status        string `json:"status"` // "trying" | "success" | "error"
	ErrorMsg      string `json:"error_msg,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
}

var (
	stateIDSeq    atomic.Uint64                           // 进程内严格递增的请求状态 ID
	stateMu       sync.RWMutex                            // 全部共享状态的互斥锁
	stateRequests = make(map[uint64]*RequestState)        // 按 ID 保存的全部请求状态
	stateWatchers = make(map[chan *RequestState]struct{}) // 全部 SSE 订阅者（用双向 chan 作 key）
	maxFinished   = 100                                   // 内存中保留的已完成请求数上限
	finishedQueue []uint64                                // FIFO 队列，记录已完成请求的 ID
)

// requestOwnerNames 是实时状态里的展示用身份（用户名 / Key 名 / 调用端 UA）。空串 = 没提供（不下发）。
// 它只承载展示值：原始 API Key、认证头、任何凭据都不进这条链路。
type requestOwnerNames struct {
	User      string
	APIKey    string
	UserAgent string
}

// newRequestState 分配请求 ID 并登记初始 running 状态，立即广播。
func newRequestState(model, endpoint string, userID, apiKeyID int) *RequestState {
	return newRequestStateWithCancel(model, endpoint, userID, apiKeyID, nil)
}

func newRequestStateWithCancel(model, endpoint string, userID, apiKeyID int, cancel context.CancelFunc) *RequestState {
	return newRequestStateWithNames(model, endpoint, userID, apiKeyID, requestOwnerNames{}, cancel)
}

// newRequestStateWithNames 在同一把 stateMu 里写完全部身份（ID + 名字 + 调用端识别）再发布首次 running：
// 名字与客户端标签必须在广播之前就位，否则订阅者会先收到一条没有它们的快照，事后才被补上。
func newRequestStateWithNames(model, endpoint string, userID, apiKeyID int, names requestOwnerNames, cancel context.CancelFunc) *RequestState {
	stateMu.Lock()
	defer stateMu.Unlock()

	state := &RequestState{
		ID:         stateIDSeq.Add(1),
		Status:     "running",
		StartedAt:  time.Now(),
		Model:      model,
		Endpoint:   endpoint,
		UserID:     userID,
		APIKeyID:   apiKeyID,
		UserName:   names.User,
		APIKeyName: names.APIKey,
		cancel:     cancel,
		Attempts:   make([]AttemptSnapshot, 0, 4),
	}
	// 客户端识别与名字同口径：在首次 running 广播之前就位，订阅者不会先收到一条空值。
	state.RequestUserAgent = truncateUserAgentForLog(names.UserAgent)
	if state.RequestUserAgent != "" {
		state.ClientLabel = ParseClientLabel(state.RequestUserAgent)
	}
	stateRequests[state.ID] = state
	publishStateLocked(state)
	return state
}

// startRound 记录本轮选中的目标渠道和模型，进入发送状态，广播更新。
func (s *RequestState) startRound(channelName, upstreamModel string) int {
	stateMu.Lock()
	defer stateMu.Unlock()

	s.Round++
	s.TargetChannel = channelName
	s.TargetModel = upstreamModel
	s.Sending = true
	s.Error = ""

	// 记录到 attempts
	s.Attempts = append(s.Attempts, AttemptSnapshot{
		Round:         s.Round,
		ChannelName:   channelName,
		UpstreamModel: upstreamModel,
		Status:        "trying",
	})

	publishStateLocked(s)
	return s.Round
}

// finishRound 记录本轮上游结果，errText 为空表示成功。
func (s *RequestState) finishRound(errText string, latencyMs int64) {
	stateMu.Lock()
	defer stateMu.Unlock()

	s.Sending = false
	s.Error = errText

	// 更新最后一次 attempt 的状态
	if len(s.Attempts) > 0 {
		last := &s.Attempts[len(s.Attempts)-1]
		if errText == "" {
			last.Status = "success"
		} else {
			last.Status = "error"
			last.ErrorMsg = errText
		}
		last.LatencyMs = latencyMs
	}

	publishStateLocked(s)
}

// BindCancel 绑定当前请求的取消函数
func (s *RequestState) BindCancel(cancel context.CancelFunc) {
	if s == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	s.cancel = cancel
}

// BindInterventionID 绑定关联的救援干预ID并广播
func (s *RequestState) BindInterventionID(interventionID string) {
	if s == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	s.InterventionID = interventionID
	publishStateLocked(s)
}

// CancelRunningRequest 取消指定的运行中请求
func CancelRunningRequest(id uint64, expectedStartedAt time.Time) error {
	var cancelFn context.CancelFunc

	stateMu.Lock()
	state, exists := stateRequests[id]
	if !exists {
		stateMu.Unlock()
		return ErrRunningRequestNotFound
	}
	if !state.StartedAt.Equal(expectedStartedAt) {
		stateMu.Unlock()
		return ErrRunningRequestConflict
	}
	if state.Status != "running" {
		stateMu.Unlock()
		return ErrRunningRequestConflict
	}
	if state.cancelCanceled {
		// 已请求取消，幂等成功
		stateMu.Unlock()
		return nil
	}
	if state.cancel == nil {
		stateMu.Unlock()
		return ErrRunningRequestConflict
	}
	state.cancelCanceled = true
	cancelFn = state.cancel
	stateMu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	return nil
}

// bindAttemptCancel enables rescue only while a stream attempt has not committed content.
func (s *RequestState) bindAttemptCancel(cancel context.CancelFunc, stream bool) {
	if s == nil {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	s.attemptCancel = cancel
	s.Rescuable = cancel != nil && stream && s.Status == "running" && !s.cancelCanceled && !s.businessCommitted && !s.rescueRequested && s.InterventionID == ""
	publishStateLocked(s)
}

// commitBusiness serializes the first business write against an operator rescue request.
func (s *RequestState) commitBusiness() error {
	if s == nil {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.rescueRequested {
		return errRunningRequestRescue
	}
	if !s.businessCommitted {
		s.businessCommitted = true
		s.Rescuable = false
		publishStateLocked(s)
	}
	return nil
}

func (s *RequestState) consumeRescueRequest() bool {
	stateMu.Lock()
	defer stateMu.Unlock()
	requested := s.rescueRequested
	s.rescueRequested = false
	return requested
}

// RescueRunningRequest cancels only the current attempt, never the client's parent request.
func RescueRunningRequest(id uint64, expectedStartedAt time.Time) error {
	stateMu.Lock()
	s, exists := stateRequests[id]
	if !exists {
		stateMu.Unlock()
		return ErrRunningRequestNotFound
	}
	if !s.StartedAt.Equal(expectedStartedAt) || s.Status != "running" || s.cancelCanceled {
		stateMu.Unlock()
		return ErrRunningRequestConflict
	}
	if s.rescueRequested || s.InterventionID != "" {
		stateMu.Unlock()
		return nil
	}
	if !s.Rescuable || s.attemptCancel == nil || s.businessCommitted {
		stateMu.Unlock()
		return ErrRunningRequestConflict
	}
	s.rescueRequested = true
	s.Rescuable = false
	cancel := s.attemptCancel
	publishStateLocked(s)
	stateMu.Unlock()
	cancel()
	return nil
}

// markBlocked 只记录审查拦截终态；不计入上游成功或故障。
func (s *RequestState) markBlocked() {
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.Status != "running" {
		return
	}
	s.cancel = nil
	s.attemptCancel = nil
	s.Rescuable = false
	s.Status = "blocked"
	s.Error = ""
	now := time.Now()
	s.FinishedAt = &now
	s.TotalLatency = now.Sub(s.StartedAt).Milliseconds()
	publishStateLocked(s)
	enqueueFinishedLocked(s.ID)
}

// markSuccess 标记请求成功完成。
func (s *RequestState) markSuccess() {
	stateMu.Lock()
	defer stateMu.Unlock()

	if s.Status != "running" {
		return
	}
	s.cancel = nil
	s.attemptCancel = nil
	s.Rescuable = false
	s.Status = "success"
	s.Error = ""
	now := time.Now()
	s.FinishedAt = &now
	s.TotalLatency = now.Sub(s.StartedAt).Milliseconds()

	publishStateLocked(s)
	enqueueFinishedLocked(s.ID)
}

// markFailed 标记请求失败。
func (s *RequestState) markFailed(err string) {
	stateMu.Lock()
	defer stateMu.Unlock()

	if s.Status != "running" {
		return
	}
	s.cancel = nil
	s.attemptCancel = nil
	s.Rescuable = false
	s.Status = "failed"
	s.Error = err
	now := time.Now()
	s.FinishedAt = &now
	s.TotalLatency = now.Sub(s.StartedAt).Milliseconds()

	publishStateLocked(s)
	enqueueFinishedLocked(s.ID)
}

// markCanceled 标记请求被取消。
func (s *RequestState) markCanceled() {
	stateMu.Lock()
	defer stateMu.Unlock()

	if s.Status != "running" {
		return
	}
	s.cancel = nil
	s.attemptCancel = nil
	s.Rescuable = false
	s.Status = "canceled"
	now := time.Now()
	s.FinishedAt = &now
	s.TotalLatency = now.Sub(s.StartedAt).Milliseconds()

	publishStateLocked(s)
	enqueueFinishedLocked(s.ID)
}

// publishStateLocked 向所有 SSE 订阅者广播状态更新（调用前必须已持有 stateMu 锁）。
func publishStateLocked(state *RequestState) {
	// 复制一份，避免订阅者持有指针后被后续修改
	snapshot := *state
	snapshot.Attempts = append([]AttemptSnapshot(nil), state.Attempts...)

	for ch := range stateWatchers {
		select {
		case ch <- &snapshot:
		default:
			// 订阅者消费慢或断开，丢弃本次推送（不阻塞其他订阅者）
		}
	}
}

// enqueueFinishedLocked 将已完成请求加入 FIFO 队列，超过上限时淘汰最旧的。
func enqueueFinishedLocked(id uint64) {
	finishedQueue = append(finishedQueue, id)
	if len(finishedQueue) > maxFinished {
		// 淘汰最旧的
		oldestID := finishedQueue[0]
		finishedQueue = finishedQueue[1:]
		delete(stateRequests, oldestID)
	}
}

// SubscribeRequestState 注册一个 SSE 订阅者，返回接收通道。
func SubscribeRequestState(ctx context.Context) <-chan *RequestState {
	stateMu.Lock()
	// 快照是在函数返回、handler 开始消费之前同步写入的，因此缓冲必须按当前
	// stateRequests 精确扩容；固定 16/164 在高并发请求数超过阈值时都会卡死。
	ch := make(chan *RequestState, len(stateRequests)+64)
	stateWatchers[ch] = struct{}{}
	for _, state := range stateRequests {
		snapshot := *state
		snapshot.Attempts = append([]AttemptSnapshot(nil), state.Attempts...)
		ch <- &snapshot
	}
	stateMu.Unlock()

	if ctx.Err() != nil {
		UnsubscribeRequestState(ch)
	}
	return ch
}

// UnsubscribeRequestState 取消订阅。
func UnsubscribeRequestState(ch <-chan *RequestState) {
	stateMu.Lock()
	defer stateMu.Unlock()
	// 遍历删除（因为存储的是双向 chan，而传入的是单向只读 chan）
	for key := range stateWatchers {
		if (<-chan *RequestState)(key) == ch {
			delete(stateWatchers, key)
			break
		}
	}
}

// RedactRequestState projects a stable snapshot without exposing routing details to users.
// UserName/APIKeyName 不在脱敏清单里**且不许加进去**：调用方（SSE 增量 / 快照）已经先按
// UserID 过滤到「自己的行」，名字只回答「这条请求是谁发的」，本身不含任何路由或凭据信息。
func RedactRequestState(state *RequestState, isAdmin bool) *RequestState {
	if state == nil {
		return nil
	}
	snapshot := *state
	snapshot.cancel = nil
	snapshot.attemptCancel = nil
	snapshot.Attempts = append([]AttemptSnapshot(nil), state.Attempts...)
	if !isAdmin {
		snapshot.Rescuable = false
		snapshot.InterventionID = ""
		snapshot.TargetChannel = ""
		snapshot.TargetModel = ""
		snapshot.Attempts = nil
		// Match normal-user log summaries: never expose raw upstream errors.
		snapshot.Error = ""
	}
	return &snapshot
}

// GetRequestStateSnapshot 获取当前所有请求状态的快照（供 HTTP 轮询接口）。
func GetRequestStateSnapshot() []*RequestState {
	return GetRequestStateSnapshotForUser(0, true)
}

// GetRequestStateSnapshotForUser returns admin-global state or only the caller's own
// requests. UserID/APIKeyID 随负载序列化（实时标签的用户/Key 筛选用），归属隔离不变。
func GetRequestStateSnapshotForUser(userID int, isAdmin bool) []*RequestState {
	stateMu.RLock()
	defer stateMu.RUnlock()

	snapshot := make([]*RequestState, 0, len(stateRequests))
	for _, state := range stateRequests {
		if !isAdmin && state.UserID != userID {
			continue
		}
		snapshot = append(snapshot, RedactRequestState(state, isAdmin))
	}
	return snapshot
}
