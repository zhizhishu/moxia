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
	ID         uint64 `json:"id"`
	RowVersion uint64 `json:"row_version,omitempty"`
	removed    bool
	// RequestID 是本请求**持久日志 ID** 的字符串形式（公开 request id）。
	// 与 ID（进程内递增的控制/合并键）刻意分开：用户拿 wire/历史里的 request id
	// 能对回这条正在跑或刚结束的实时行。没有持久 ID 时 omitempty 不下发。
	RequestID string    `json:"request_id,omitempty"`
	Status    string    `json:"status"` // "running" | "success" | "failed" | "blocked" | "canceled"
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
	// ClientSessionKey 只给管理员视图（publicRequestState 白名单不复制）：供暂停会话定位。
	ClientSessionKey string `json:"client_session_key,omitempty"`

	// 救援干预关联
	InterventionID string `json:"intervention_id,omitempty"`

	// 取消控制（服务端未序列化）
	cancel            context.CancelFunc `json:"-"`
	cancelCanceled    bool               `json:"-"`
	attemptCancel     context.CancelFunc `json:"-"`
	rescueRequested   bool               `json:"-"`
	businessCommitted bool               `json:"-"`
	Rescuable         bool               `json:"rescuable,omitempty"`

	// 当前轮次信息。Round/Sending/Rescuable 是**调度事实**：只给管理员。
	// 普通用户的 DTO 用字段白名单重建（见 publicRequestState），这些字段连键都不出现。
	Round         int    `json:"round,omitempty"`
	TargetChannel string `json:"target_channel,omitempty"`
	TargetModel   string `json:"target_model,omitempty"`
	Sending       bool   `json:"sending,omitempty"` // 当前轮次是否正在发送请求
	Error         string `json:"error,omitempty"`
	// BusinessCommitted 表示真实业务内容已经写到下游（仅管理员视图：它是调度/交付轨迹）。
	BusinessCommitted bool `json:"business_committed,omitempty"`

	// 终态错误。ErrorStatus/ErrorCode 对**普通用户**是统一公开值（上游类失败 →
	// 503 / service_unavailable，客户端自身错误照实），真实值只在管理员视图里
	// （raw* + RedactRequestState）。版本没有原始状态字段，这里新增的不是上游原文，
	// 只是两类投影值；上游原话仍然只在 Error 串里，且 Error 只给管理员。
	ErrorStatus    int    `json:"error_status,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
	rawErrorStatus int    `json:"-"`
	rawErrorCode   string `json:"-"`

	// 终态信息
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	TotalLatency int64      `json:"total_latency_ms,omitempty"` // 毫秒
	// ExpiresAt 是终态行在实时视图里的**服务端**过期时刻（finished_at + 保留期）。
	// 前端只读它，重连/刷新/再次收到同一帧都不续期；历史审计走落库日志，与本字段无关。
	ExpiresAt *time.Time `json:"expires_at,omitempty"`

	// 实时进度（只在内存，绝不回写计费/日志，见 request_live_progress.go）。
	// OutputTokens 是**当前轮次**已见输出；语义由 OutputTokenSource 说明（未知/估算/上游累计）。
	// FirstOutputMs 是「首个真实业务输出」相对开始时刻的毫秒数：心跳与开场帧不算首字。
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	OutputTokenSource string `json:"output_token_source,omitempty"`
	FirstOutputMs     int64  `json:"first_output_ms,omitempty"`
	FirstOutputKnown  bool   `json:"first_output_known,omitempty"`
	RescueRounds      int    `json:"rescue_rounds,omitempty"`

	// 全部尝试记录（供前端详情展开）
	Attempts []AttemptSnapshot `json:"attempts,omitempty"`

	// progress 是每请求本地计数器（原子量在指针后面：发布快照时不复制锁/原子量）。
	progress *requestLiveProgress `json:"-"`
	// outputFrozen 表示输出计数已随终态定格：此后快照只读上面三个定值字段，
	// 不再去碰本地计数器（终态行不允许被晚到的增量改写）。由 stateMu 保护。
	outputFrozen bool `json:"-"`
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
	stateIDSeq    atomic.Uint64                    // 进程内严格递增的请求状态 ID
	stateMu       sync.RWMutex                     // 全部共享状态的互斥锁
	stateRequests = make(map[uint64]*RequestState) // 按 ID 保存的全部请求状态
	// 订阅者表（stateWatchers）与终态保留环（finishedQueue）分别在 request_live_feed.go /
	// request_live_store.go：它们要守的规矩不同（可合并的进度 vs 必须补齐的终态）。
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
		StartedAt:  nowForLiveState(), // 与首字/终态同一只时钟（测试注入假钟时才能对得上）
		Model:      model,
		Endpoint:   endpoint,
		UserID:     userID,
		APIKeyID:   apiKeyID,
		UserName:   names.User,
		APIKeyName: names.APIKey,
		cancel:     cancel,
		progress:   newRequestLiveProgress(),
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
	// 换轮不沿用上一轮输出计数（首字时刻保留：它属于整个请求）。
	if s.progress != nil {
		s.progress.resetTokens()
	}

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

// BindRequestID 绑定本请求的持久日志 ID（公开 request id）。
// 只接受非空值：重复绑定不会把已有 ID 改回空。
func (s *RequestState) BindRequestID(requestID string) {
	if s == nil || requestID == "" {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if s.RequestID != "" {
		return
	}
	s.RequestID = requestID
	publishStateLocked(s)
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
		s.BusinessCommitted = true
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

// markTerminalLocked 是所有终态的唯一出口：清理控制句柄、定格输出计数、记录完成/过期时刻、发布并登记保留环。
// 四个终态（blocked/success/failed/canceled）只是状态与错误文本不同，其余口径必须一致——
// 以前四份复制粘贴，改一处漏三处（过期时刻就是这么漏掉的）。
func (s *RequestState) markTerminalLocked(status, errText string) {
	if s.Status != "running" {
		return
	}
	s.cancel = nil
	s.attemptCancel = nil
	s.Rescuable = false
	s.Sending = false
	s.Status = status
	s.Error = errText
	// 先定格输出计数再发布：终态帧带的是「这条请求到底交付了多少」的结论，
	// 之后的迟到增量、重连快照都读同一份定值（C10/C14）。
	s.freezeOutputLocked()
	markFinishedLocked(s, nowForLiveState())
	publishStateLocked(s)
	enqueueFinishedLocked(s)
}

// freezeOutputLocked 把本轮输出进度定格成定值（调用前必须持有 stateMu）。
//
// 首字为 0 且来源为空 = 从未观察到可信输出：终态行据此显示「未交付」，
// 不再让 UI 显示「等待首字」——请求已经结束，不会再有首字了。
func (s *RequestState) freezeOutputLocked() {
	if s.outputFrozen {
		return
	}
	delete(liveTailDue, s)
	s.outputFrozen = true
	if s.progress == nil {
		return
	}
	sample := s.progress.freeze(s.StartedAt)
	s.OutputTokens = sample.Tokens
	s.OutputTokenSource = sample.Source
	s.FirstOutputMs = sample.FirstMs
	s.FirstOutputKnown = sample.FirstKnown
}

// markBlocked 只记录审查拦截终态；不计入上游成功或故障。
func (s *RequestState) markBlocked() {
	stateMu.Lock()
	defer stateMu.Unlock()
	s.markTerminalLocked("blocked", "")
}

// markSuccess 标记请求成功完成。
func (s *RequestState) markSuccess() {
	stateMu.Lock()
	defer stateMu.Unlock()
	s.markTerminalLocked("success", "")
}

// markFailed 标记请求失败（没有可投影的错误对象时用，例如内部图片链的本地错误）。
func (s *RequestState) markFailed(err string) {
	s.markFailedWithProjection(err, 0, "", 0, "")
}

// markCanceled 标记请求被取消。
func (s *RequestState) markCanceled() {
	stateMu.Lock()
	defer stateMu.Unlock()
	s.markTerminalLocked("canceled", "")
}

// RedactRequestState projects a stable snapshot without exposing routing details to users.
// UserName/APIKeyName 不在脱敏清单里**且不许加进去**：调用方（SSE 增量 / 快照）已经先按
// UserID 过滤到「自己的行」，名字只回答「这条请求是谁发的」，本身不含任何路由或凭据信息。
func RedactRequestState(state *RequestState, isAdmin bool) *RequestState {
	if state == nil {
		return nil
	}
	snapshot := buildStateSnapshot(state)
	if !isAdmin {
		return publicRequestState(snapshot)
	}
	// 管理员看真相：有真实上游状态/错误码就盖掉公开投影值；没有时（例如网关自己的
	// 本地 429 限流）公开值本身就是真相，不许抹成 0/""。
	if snapshot.rawErrorStatus != 0 || snapshot.rawErrorCode != "" {
		snapshot.ErrorStatus, snapshot.ErrorCode = snapshot.rawErrorStatus, snapshot.rawErrorCode
	}
	return snapshot
}

// publicRequestState 用**字段白名单**重建普通用户可见的 DTO。
//
// 普通用户只该看到：状态、模型、时间、输出 token 计数/首字、公开 request id、统一公开错误码。
// round、sending、目标渠道/上游模型、attempts、救援轮数、救援关联、原始错误、粘性命中都是
// 调度事实，**根本不复制**——不是「拼完再清零」：以后往 RequestState 加字段时，默认不外露。
func publicRequestState(snapshot *RequestState) *RequestState {
	return &RequestState{
		ID:                snapshot.ID,
		RowVersion:        snapshot.RowVersion,
		RequestID:         snapshot.RequestID,
		Status:            snapshot.Status,
		StartedAt:         snapshot.StartedAt,
		Model:             snapshot.Model,
		Endpoint:          snapshot.Endpoint,
		UserID:            snapshot.UserID,
		APIKeyID:          snapshot.APIKeyID,
		UserName:          snapshot.UserName,
		APIKeyName:        snapshot.APIKeyName,
		RequestUserAgent:  snapshot.RequestUserAgent,
		ClientLabel:       snapshot.ClientLabel,
		ErrorStatus:       snapshot.ErrorStatus,
		ErrorCode:         snapshot.ErrorCode,
		FinishedAt:        snapshot.FinishedAt,
		TotalLatency:      snapshot.TotalLatency,
		ExpiresAt:         snapshot.ExpiresAt,
		OutputTokens:      snapshot.OutputTokens,
		OutputTokenSource: snapshot.OutputTokenSource,
		FirstOutputMs:     snapshot.FirstOutputMs,
		FirstOutputKnown:  snapshot.FirstOutputKnown,
	}
}

// GetRequestStateSnapshot 获取当前所有请求状态的快照（供 HTTP 轮询接口）。
func GetRequestStateSnapshot() []*RequestState {
	return GetRequestStateSnapshotForUser(0, true)
}

// GetRequestStateSnapshotForUser returns admin-global state or only the caller's own
// requests. UserID/APIKeyID 随负载序列化（实时标签的用户/Key 筛选用），归属隔离不变。
func GetRequestStateSnapshotForUser(userID int, isAdmin bool) []*RequestState {
	stateMu.Lock()
	defer stateMu.Unlock()
	// 读时校验：过了保留期的终态不再出现在快照里（清扫定时器之外的第二道保证）。
	pruneFinishedStatesLocked(nowForLiveState())

	snapshot := make([]*RequestState, 0, len(stateRequests))
	for _, state := range stateRequests {
		if !isAdmin && state.UserID != userID {
			continue
		}
		snapshot = append(snapshot, RedactRequestState(state, isAdmin))
	}
	return snapshot
}
