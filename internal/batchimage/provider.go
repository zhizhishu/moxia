package batchimage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

// Provider 是"一个能跑离线批处理生图的上游"的全部能力。
//
// 【界面为什么这么窄】只有五件事：交出去、问进度、撤单、拿结果、清残留。
// 别的一律不做——不让 provider 碰数据库、不让它算钱、不让它决定路由。
// 这样每个 provider 都能用一个假服务器完整测出来，也不用为了测它去连真上游。
type Provider interface {
	// Name 返回 model.BatchImageProvider* 里的一个值。
	Name() string

	// Submit 把一批请求交给上游，返回"以后怎么找它"。
	// 上层保证：调用时 status 是 queued，且这一单已经预扣过钱了。
	Submit(ctx context.Context, request SubmitRequest) (*SubmitResult, error)

	// Poll 问一次进度。上层保证：调用时 status 是 submitted。
	Poll(ctx context.Context, request PollRequest) (*PollResult, error)

	// Cancel 尽力撤单。**不保证成功**：上游可能已经开始跑了。
	// 返回 nil 只代表"请求发出去了"，不代表上游已经停下。
	Cancel(ctx context.Context, request CancelRequest) error

	// OpenResult 打开结果对象，调用方从中逐行读。
	// 上层保证：调用时上游已经报完成。
	OpenResult(ctx context.Context, request ResultRequest) (io.ReadCloser, error)

	// Cleanup 清理我们在上游留下的东西（输入文件等）。尽力而为。
	Cleanup(ctx context.Context, request CleanupRequest) error
}

// ChannelContext 是 provider 干活需要的渠道信息（**凭证已经解出来了**）。
//
// 【为什么把密钥放在这里而不是让 provider 自己去查库】provider 不该碰数据库：
// 一旦它能自己取密钥，就没法用一个纯内存的假渠道测它，也没法保证"取密钥"这件事
// 只有一条路径（那条路径上有健康检查、key 轮换、熔断）。
type ChannelContext struct {
	ChannelID            int
	ChannelKeyID         int
	CredentialGeneration int
	// BaseURL 是渠道配置的上游地址（空 = 用该 provider 的默认地址）。
	BaseURL string
	// APIKey 是渠道密钥。对 gemini_api 是 API key；对 Vertex 是服务账号 JSON 原文。
	APIKey string
	// ProjectID / Location / GCSBucket / GCSPrefix 只有 Vertex 用得上。
	ProjectID string
	Location  string
	GCSBucket string
	GCSPrefix string
	// Headers 是渠道自定义请求头（照抄渠道配置，供需要伪装的场景用）。
	Headers map[string]string
	// HTTPTimeout 是整个上游调用的超时（含上传/下载）。
	HTTPTimeout time.Duration
	// MaxConcurrent / RPMLimit / TPMLimit 是这个渠道的运行期限额（0 = 不限），
	// 口径与 relay 的渠道硬闸一致：并发位 + 滑动 60 秒的 RPM/TPM。
	//
	// 【为什么钉在这里】提交那一刻选定的渠道与 Key 会写进任务行，之后每一轮都由
	// 任务行还原出这份快照。额度紧张时**不许**改用别的 Key 或别的渠道：批处理换
	// 一家上游等于批次句柄作废、钱也没法按原任务结算。所以限额跟绑定一起走，
	// 而不是在 provider 里重新查库挑一条更空的路。
	MaxConcurrent int
	RPMLimit      int
	TPMLimit      int
}

// ErrChannelGateBusy 表示渠道闸这一拍没名额（并发位 / RPM / TPM 任一维满）。
//
// 它是**准入拒绝**，不是上游失败：调用方必须原样留待下一轮，不改状态、不加尝试、
// 不动钱，也不许换 Key 或换渠道绕开。
var ErrChannelGateBusy = errors.New("batch image: channel gate has no room")

// ChannelGateTicket 是一个 provider 协议动作持有的渠道闸门票：并发位 + RPM + TPM。
//
// 【为什么一张票覆盖整个动作，而不是每次 HTTP 一跳一张】动作内部的跳数是实现细节：
// Gemini 的「上传 + 创建」、Vertex 的「鉴权 + GCS 上传 + 创建」都只是一次真实操作。
// 若每跳各占一次名额，RPM=1 的渠道会在自己刚占的名额上卡死第二跳——上传完永远
// 轮不到创建。内部跳数只用于观察，不各占名额。
type ChannelGateTicket struct {
	admission *balancer.GateAdmission
}

// Seal 标记「字节已出门」：此后 Release 只还并发位，RPM/TPM 名额留到自然滑出。
// 幂等，nil 安全。
func (t *ChannelGateTicket) Seal() {
	if t == nil {
		return
	}
	t.admission.Seal()
}

// Release 归还并发位；**没封口**的一并退还 RPM/TPM 预占（发送前就失败可退）。
// 幂等，nil 安全。
func (t *ChannelGateTicket) Release() {
	if t == nil {
		return
	}
	t.admission.Release()
}

// AdmitOperation 零等待占一张票：拿不到就立刻返回 ErrChannelGateBusy，不排队。
//
// 【为什么不等】批处理本来就是下一轮再来的模型，为一个名额在 worker 里阻塞几十秒
// 只会把 4 个并发槽全堵住。渠道 ID 无效（假的/没绑定的上下文）时闸门不接管，
// 返回一张什么都不做的票。
//
// 【这是**唯一**的占票点】一次 provider 操作（提交、轮询、撤单、打开结果）内部可能
// 发好几跳 HTTP，但只在这里认一张票；调用方（content.go 的取图/撤单入口、handler、
// worker）**不得**在它外面再占一张：两层各占一张时，并发位=1 的渠道上第二张必然被
// 第一张自己挡住（channel_concurrency_limit），多分片读取与撤单会自我卡死，而且一次
// 操作会吃掉渠道两份 RPM 名额。调用方想先确认闸有没有空位，用 content.go 里那道
// 只检票、不占名额的 AcquireChannelTicket。
func (c ChannelContext) AdmitOperation(ctx context.Context, estInputTokens int64) (*ChannelGateTicket, error) {
	admission, reason := balancer.AdmitChannelGate(ctx, c.ChannelID, c.MaxConcurrent, c.RPMLimit, c.TPMLimit, estInputTokens, 0, nil)
	if admission == nil {
		return nil, fmt.Errorf("%w: %s", ErrChannelGateBusy, reason)
	}
	return &ChannelGateTicket{admission: admission}, nil
}

// estimateModelInputTokens 按仓内既有的 len/4 口径估算**真正送模型**的输入 token
// （与 relay 渠道闸的 TPM 预占同一口径）。批处理送模型的就是这份 JSONL。
func estimateModelInputTokens(jsonl []byte) int64 {
	return int64(len(jsonl) / 4)
}

// gatedResultReader 让结果读取器持有门票：Close 时归还并发位。
//
// 【为什么票要活到读完】读结果是一段可能几十秒、几十 MB 的操作，一打开就还票会让
// 同渠道立刻挤进新请求，读流被限流打断；而票不还就一定漏（并发位只减不加）。
type gatedResultReader struct {
	io.ReadCloser
	ticket *ChannelGateTicket
}

func (r *gatedResultReader) Close() error {
	err := r.ReadCloser.Close()
	r.ticket.Release()
	r.ticket = nil
	return err
}

// SubmitRequest 是一次提交。
type SubmitRequest struct {
	Channel ChannelContext
	// BatchID 是我们的批号，用来生成幂等的上游对象名（重启重放不会造出两份输入）。
	BatchID string
	// Model 是**上游**模型名（已过 model_mapping）。
	Model string
	// DisplayName 是给上游看的批次名（用我们的批号，便于双向对照）。
	DisplayName string
	// JSONL 是已经构建好的输入内容。
	JSONL []byte
	// Items 与 JSONL 同序，provider 需要它来知道条目数与 key。
	Items []SubmitItem
}

// SubmitResult 是提交的结果，全部字段都会被写回 job 行。
type SubmitResult struct {
	// ProviderJobName 是上游批次句柄（后面 Poll/Cancel 都靠它）。
	ProviderJobName string
	// ProviderInputRef 是我们在上游留下的输入对象引用（用于清理/排查）。
	ProviderInputRef string
	// ProviderOutputRef 是结果对象引用（部分上游提交时就给，部分要等完成）。
	ProviderOutputRef string
	// RawState 是上游此刻的状态串，仅用于展示。
	RawState string
	// InternalState 是归一化后的状态，决定 status 怎么推进。
	InternalState InternalState
}

// PollRequest 是一次进度查询。
type PollRequest struct {
	Channel ChannelContext
	BatchID string
	Model   string
	// JobName / OutputRef 是提交时存下来的上游引用。
	JobName   string
	OutputRef string
}

// PollResult 是一次进度查询的结果。
type PollResult struct {
	RawState      string
	InternalState InternalState
	OutputRef     string
	// ErrorCode / ErrorMessage 只在 InternalState 是失败/过期时给。
	ErrorCode    string
	ErrorMessage string
}

// CancelRequest 是一次撤单。
type CancelRequest struct {
	Channel ChannelContext
	BatchID string
	Model   string
	JobName string
}

// ResultRequest 是打开结果对象。
type ResultRequest struct {
	Channel   ChannelContext
	BatchID   string
	Model     string
	OutputRef string
}

// CleanupRequest 是清理上游残留。
type CleanupRequest struct {
	Channel  ChannelContext
	BatchID  string
	InputRef string
	// DeleteInput / DeleteOutput 说明要删什么。两个都 false 时 provider 应直接返回。
	DeleteInput  bool
	DeleteOutput bool
}

// InternalState 是**归一化后**的上游状态。
//
// 【为什么要有这一层】两家上游的状态串完全不同（Gemini 的 JOB_STATE_* 与 Vertex 的
// 作业状态），而"接下来该谁动"只有四种答案。上层只认这四种，新增一个上游时
// 只需把它的状态串映射过来，推进逻辑一行都不用改。
type InternalState string

const (
	// InternalStateQueued 上游收了但还没开始跑。
	InternalStateQueued InternalState = "queued"
	// InternalStateRunning 上游正在跑。
	InternalStateRunning InternalState = "running"
	// InternalStateSucceeded 跑完了，结果可取。
	InternalStateSucceeded InternalState = "succeeded"
	// InternalStateFailed 上游侧失败了。
	InternalStateFailed InternalState = "failed"
	// InternalStateCancelled 上游侧已撤单。
	InternalStateCancelled InternalState = "cancelled"
	// InternalStateExpired 上游侧过期了（保留期到了）。
	InternalStateExpired InternalState = "expired"
)

// IsTerminal 报告这个归一化状态是否已经结束。
func (s InternalState) IsTerminal() bool {
	switch s {
	case InternalStateSucceeded, InternalStateFailed, InternalStateCancelled, InternalStateExpired:
		return true
	}
	return false
}

// ErrProviderNotConfigured 表示渠道缺少该上游必需的配置。
//
// 【为什么要单独一个错误】"渠道没配好"和"上游挂了"对运维是两件完全不同的事：
// 前者要人去改配置，后者要人去看上游。混成一个错误会让人一直去查上游。
var ErrProviderNotConfigured = errors.New("batch image provider is not configured for this channel")

// ErrProviderUnsupportedModel 表示渠道没有声明承接这个模型的批处理。
var ErrProviderUnsupportedModel = errors.New("batch image model is not enabled on this channel")

// ProviderFor 按渠道配置造出对应的 provider。
//
// 返回错误而不是 nil provider：nil 会被一路传下去，最后在某个远端调用处
// 变成 panic 或者一句毫无线索的空指针错误。
func ProviderFor(channel *model.Channel) (Provider, error) {
	if channel == nil {
		return nil, ErrProviderNotConfigured
	}
	provider := channel.BatchImageProvider()
	switch provider {
	case model.BatchImageProviderGeminiAPI:
		return newGeminiProvider(), nil
	case model.BatchImageProviderVertex:
		return newVertexProvider(), nil
	case "":
		return nil, ErrProviderNotConfigured
	default:
		return nil, ErrProviderNotConfigured
	}
}
