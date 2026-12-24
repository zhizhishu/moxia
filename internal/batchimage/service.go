package batchimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 编排层：提交、推进、结算、取图。
//
// 【这一层为什么存在】provider 只知道"怎么跟一家上游说话"，不知道钱、不知道
// 谁的任务、不知道重试。把这三件事集中在 service 里，provider 才能用一个假服务器
// 完整测完，而钱的部分只有一条路径可以走。
//
// 【钱的铁律】提交时预扣、终态时按**实际成功条数**结算、失败路径幂等退款。
// 三个写者（推进器、客户端取消、过期清扫）都可能碰到同一条任务，所以钱只在
// op.BatchImageSettleBilling 里动：那个事务把「抢结算权 + 退款 + 写金额」合成一步，
// 抢不到 settled_at 的那次什么也不做（不存在"先抢权再动钱"的中间态）。

// 一批任务的处理常量。
const (
	// defaultMaxItems 是单批最多条数。1000 而不是无限：一条 4K 图的成本不低，
	// 一个手滑的脚本提交一万条，用户醒来会看到一张吓人的账单。
	defaultMaxItems = 1000
	// defaultMaxConcurrentJobsPerOwner 是同一用户同时在跑的批次数上限。
	defaultMaxConcurrentJobsPerOwner = 4
	// defaultRetentionHours 是任务记录与上游产物的保留期。
	defaultRetentionHours = 48
	// maxPromptChars 是单条 prompt 的长度上限（按字符，不是字节）。
	maxPromptChars = 8000
	// maxPublicErrorChars 是对外错误消息的截断长度。
	maxPublicErrorChars = 500
)

// Settings 是编排层需要的配置快照。
//
// 传值而不是每次去读 setting：一轮处理里开关被改会让同一条任务前后依据不一致。
type Settings struct {
	// Enabled 是总开关。关掉时提交一律 404（不是 403：403 会让人以为是自己权限不够去要权限）。
	Enabled bool
	// MaxItems 是单批条数上限。
	MaxItems int
	// MaxConcurrentJobsPerOwner 是每人并发批次数上限。
	MaxConcurrentJobsPerOwner int
	// RetentionHours 是保留期。
	RetentionHours int
	// UnitPrice 是每条成功图片的价格。0 表示不计费。
	UnitPrice float64
}

// Normalize 补齐零值，保证下游拿到的是一份可用配置。
func (s Settings) Normalize() Settings {
	if s.MaxItems <= 0 {
		s.MaxItems = defaultMaxItems
	}
	if s.MaxConcurrentJobsPerOwner <= 0 {
		s.MaxConcurrentJobsPerOwner = defaultMaxConcurrentJobsPerOwner
	}
	if s.RetentionHours <= 0 {
		s.RetentionHours = defaultRetentionHours
	}
	return s
}

// Service 是编排入口。
type Service struct {
	// Settings 返回当前配置。做成函数是为了每轮取最新值（设置页改完立刻生效），
	// 同时又能在一轮之内保持一致。
	Settings func(ctx context.Context) Settings

	// Resolver 按 id 取渠道与密钥。抽成接口是为了测试能塞一个不碰数据库的实现。
	Resolver ChannelResolver
}

// ChannelResolver 解析出"这条任务该用哪个渠道、哪个 key"。
type ChannelResolver interface {
	// Resolve 返回渠道与该渠道下可用的密钥。currency 里带着已解出的密钥原文。
	Resolve(ctx context.Context, channelID, channelKeyID int) (*model.Channel, *model.ChannelKey, error)
}

// ErrDisabled 表示批处理功能被关掉了。
var ErrDisabled = errors.New("batch image is disabled")

// ErrNotFound 表示任务不存在 / 不属于你 / 已过期（三者对调用方一律 404）。
var ErrNotFound = errors.New("batch image job not found")

// ErrTooManyItems 表示超过单批条数上限。
var ErrTooManyItems = errors.New("batch image job has too many items")

// ErrTooManyActiveJobs 表示并发批次数超限。
var ErrTooManyActiveJobs = errors.New("too many active batch image jobs")

// ErrInsufficientQuota 表示账户余额/月卡额度不够预扣。
var ErrInsufficientQuota = op.ErrBatchImageInsufficientFunds

// ErrIdempotencyConflict 表示同一个幂等键配了不同的请求体。
var ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")

// PolicyReplayRejection is a local denial before any job or quota hold is created.
type PolicyReplayRejection struct {
	Code, Message string
}

func (e *PolicyReplayRejection) Error() string { return e.Message }

// SubmitInput 是一次提交的全部输入（已由 handler 解析完）。
type SubmitInput struct {
	OwnerUserID  int
	OwnerTokenID int
	// Model 是**客户端请求的**模型名（校验与计量用），真正发给上游的是映射后的名字。
	Model            string
	Task             string
	Items            []SubmitItem
	ResponseMimeType string
	AspectRatio      string
	ImageSize        string
	IdempotencyKey   string
	Metadata         map[string]string
	// Provider 只用于校验（必须是已知值）；选哪个渠道由 ResolveChannel 决定。
	Provider string
	// AccessPlan 是这次请求解析出的档（计价按它的计费档缩放；为 nil 时按 Key 主档解析）。
	AccessPlan *model.AccessPlan
	// PlanRequired 表示这次请求处在方案语义里（Key 有绑定 / 点名了方案 / 鉴权出口有解析结果）：
	// 候选渠道必须与本档、本模型的合法成员/目标取交集，AccessPlan 为 nil 时直接 fail closed。
	PlanRequired bool
}

// Submit 落一条待执行的任务。
//
// 【为什么提交不等上游】上游的一次提交可能要几十秒（上传 JSONL）。
// 放在 HTTP 请求里等，客户端超时重试就会造出两条任务。所以提交只做本地的事：
// 校验、预扣、落库，然后立刻返回，由推进器去交给上游。
func (s *Service) Submit(ctx context.Context, input SubmitInput) (*model.BatchImageJob, error) {
	input.Task = strings.ToUpper(strings.TrimSpace(input.Task))
	settings := s.settings(ctx)
	if !settings.Enabled {
		return nil, ErrDisabled
	}

	if input.OwnerUserID <= 0 {
		return nil, fmt.Errorf("batch image: submit without an owner")
	}
	if len(input.Items) == 0 {
		return nil, fmt.Errorf("batch image: submit without items")
	}
	if len(input.Items) > settings.MaxItems {
		return nil, fmt.Errorf("%w: %d items, at most %d allowed", ErrTooManyItems, len(input.Items), settings.MaxItems)
	}
	for index := range input.Items {
		if promptLen := len([]rune(input.Items[index].Prompt)); promptLen > maxPromptChars {
			return nil, fmt.Errorf("batch image: item %q prompt is %d characters, at most %d allowed",
				input.Items[index].CustomID, promptLen, maxPromptChars)
		}
	}
	// 输出单位：一条子项就一张图；多图交付未实现，所以在**受理**这一步就拒（见 batchImageOutputsPerItem）。
	if err := validateOutputUnits(input.Items, input.Task); err != nil {
		return nil, err
	}

	if digest, ok := batchImagePolicyDigest(input.Items, input.ResponseMimeType, input.AspectRatio, input.ImageSize, input.Task); ok {
		if _, code, message, hit := relay.CheckPolicyReplayDigest(input.OwnerUserID, input.OwnerTokenID, digest); hit {
			return nil, &PolicyReplayRejection{Code: code, Message: message}
		}
	}

	// 幂等：同一个 key 再来一次，先看有没有旧任务。
	if key := strings.TrimSpace(input.IdempotencyKey); key != "" {
		existing, err := op.BatchImageGetByIdempotencyKey(ctx, input.OwnerUserID, input.OwnerTokenID, key)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			if existing.RequestHash != s.requestHash(input) {
				// 同一个 key 配不同请求体是客户端 bug。默默返回旧任务会让它
				// 以为新请求生效了。
				return nil, ErrIdempotencyConflict
			}
			return existing, nil
		}
	}

	// 选渠：**提交那一刻**选一次，把渠道与 key 钉在任务行上。
	//
	// 为什么不等到 worker 再选：批处理一旦交给某家上游，中途换渠道意味着
	// 批次句柄作废、钱没法算。所以这里选完就固定，渠道后来挂了就如实失败退款。
	//
	// 候选渠道必须先过方案边界（input.AccessPlan + input.PlanRequired）：档外渠道一律不选。
	selection, err := SelectChannelInPlan(ctx, PlanContext{Plan: input.AccessPlan, Required: input.PlanRequired}, input.Model)
	if err != nil {
		return nil, err
	}
	if provider := strings.TrimSpace(input.Provider); provider != "" && provider != selection.Provider {
		// 客户端声明了 provider 但选中的渠道不是那一家：以渠道为准，但要说清楚。
		// 允许这种情况（客户端只是偏好），不因此拒绝——渠道配置才是权威。
		log.Debugf("batch image: submit asked for provider %q, channel %d uses %q",
			provider, selection.Channel.ID, selection.Provider)
	}

	// 并发上限：按用户算，不按 key 算。一个人开四个 key 也不该能开八条并发批次。
	active, err := op.BatchImageCountActiveForOwner(ctx, input.OwnerUserID)
	if err != nil {
		return nil, err
	}
	if int(active) >= settings.MaxConcurrentJobsPerOwner {
		return nil, fmt.Errorf("%w: %d active, at most %d allowed",
			ErrTooManyActiveJobs, active, settings.MaxConcurrentJobsPerOwner)
	}

	// 计价：设置页单价 × 请求绑定档位的倍率，**只算这一次**，随后冻结到任务行上
	// （见 pricing.go）。两支提交（配额 / 普通）与结算共用这一份冻结值。
	priced := settings
	priced.UnitPrice = batchImageUnitPrice(ctx, input.AccessPlan, input.OwnerTokenID, input.Model, settings.UnitPrice)

	return s.submitFunded(ctx, input, priced, selection)
}

// requestHash 算幂等指纹。
//
// 只把**会影响结果**的字段算进去：metadata 这类不影响生图结果的字段不参与，
// 否则客户端换个 trace id 就会被判成请求体变了。
func (s *Service) requestHash(input SubmitInput) string {
	payload := map[string]any{
		"model":              input.Model,
		"response_mime_type": input.ResponseMimeType,
		"aspect_ratio":       input.AspectRatio,
		"image_size":         input.ImageSize,
		"provider":           input.Provider,
		"items":              fingerprintItems(input.Items),
	}
	if input.Task != "" {
		payload["task"] = input.Task
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return op.BatchImageRequestHash(raw)
}

// fingerprintItems 把输入条目变成稳定的指纹串。
func fingerprintItems(items []SubmitItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		refs := make([]string, 0, len(item.ReferenceImages))
		for _, image := range item.ReferenceImages {
			// 参考图按内容的哈希参与指纹：同一张图换个文件名不算新请求。
			refs = append(refs, image.MimeType+"|"+op.BatchImageRequestHash(append([]byte(nil), image.Data...))+"|"+image.FileURI)
		}
		out = append(out, map[string]any{
			"custom_id": item.CustomID,
			"prompt":    item.Prompt,
			"count":     item.OutputCount,
			"refs":      refs,
		})
	}
	return out
}

// redactItemsForStorage 把条目转成可入库的形状（**不含参考图字节**）。
//
// 参考图可能是几 MB 的 base64。把整批塞进一行 JSON 会让这条记录大到拖慢每次查询，
// 而且我们本来就只在提交那一刻需要它。
func redactItemsForStorage(items []SubmitItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, map[string]any{
			"custom_id":     item.CustomID,
			"prompt":        item.Prompt,
			"output_count":  item.OutputCount,
			"ref_image_cnt": len(item.ReferenceImages),
		})
	}
	return out
}

// previewOf 取 prompt 的前若干字符做预览。
func previewOf(prompt string) string {
	const previewRunes = 80
	runes := []rune(strings.TrimSpace(prompt))
	if len(runes) <= previewRunes {
		return string(runes)
	}
	return string(runes[:previewRunes]) + "…"
}

// validateBuildable 用真正的构建器试跑一次。
//
// 【为什么在这里试构建】客户端能在提交时看到"第 3 条缺 prompt"，而不是等几分钟后
// 看到一条莫名失败。构建器的校验规则只有一份（BuildJSONL），这里复用它而不是
// 另写一套——两套校验迟早会不一致。
func validateBuildable(input SubmitInput) error {
	_, err := BuildJSONL(BuildRequest{
		Task:             input.Task,
		Items:            input.Items,
		ResponseMimeType: input.ResponseMimeType,
		AspectRatio:      input.AspectRatio,
		ImageSize:        input.ImageSize,
	})
	return err
}

// settings 取配置快照。
func (s *Service) settings(ctx context.Context) Settings {
	if s.Settings == nil {
		return Settings{}.Normalize()
	}
	return s.Settings(ctx).Normalize()
}

// Settle 按实际成功条数结算一条已到终态的任务。返回是否真的结算了。
//
// 【绝不在非终态调用】调用方必须先确认上游已经给出终态。提前结算等于按"零成功"
// 退款，而任务其实还在跑——用户拿了退款又拿了图。
//
// 【幂等靠什么】不再靠"先抢权再动钱"的三段式，而是 op.BatchImageSettleBilling 的
// 单事务：抢 settled_at、退款、写金额要么全成要么全不成。所以这里没有"数不出条目数
// 就还权"这种补偿分支（它本身也是个会漏的窗口）。
func (s *Service) Settle(ctx context.Context, job *model.BatchImageJob) (bool, error) {
	if job == nil {
		return false, fmt.Errorf("batch image: settle nil job")
	}
	if !model.IsTerminalBatchImageJobStatus(job.Status) {
		return false, fmt.Errorf("batch image: settle called on non-terminal status %q", job.Status)
	}

	return op.BatchImageSettleBilling(ctx, job.ID, job.OwnerUserID)
}

// PublicError 把内部错误压成可以给客户端看的形状。
//
// 上游消息已经在 provider 里过了一遍脱敏；这里再截断一次，防止一个超长
// HTML 错误页被原样吐给客户端。
func PublicError(err error) (code string, message string) {
	if err == nil {
		return "", ""
	}
	switch {
	case errors.Is(err, ErrDisabled):
		return "BATCH_IMAGE_DISABLED", "batch image is disabled on this deployment"
	case errors.Is(err, ErrNotFound):
		return "BATCH_IMAGE_NOT_FOUND", "batch image job not found"
	case errors.Is(err, ErrTooManyItems):
		return "BATCH_IMAGE_TOO_MANY_ITEMS", truncateText(err.Error(), maxPublicErrorChars)
	case errors.Is(err, ErrTooManyActiveJobs):
		return "BATCH_IMAGE_TOO_MANY_ACTIVE_JOBS", truncateText(err.Error(), maxPublicErrorChars)
	case errors.Is(err, ErrIdempotencyConflict):
		return "BATCH_IMAGE_IDEMPOTENCY_CONFLICT", "the idempotency key was reused with a different request body"
	case errors.Is(err, ErrUnsupportedOutputCount):
		return "BATCH_IMAGE_UNSUPPORTED_OUTPUT_COUNT", truncateText(err.Error(), maxPublicErrorChars)
	case errors.Is(err, ErrModelOutsidePlan):
		return "BATCH_IMAGE_MODEL_OUTSIDE_PLAN", truncateText(err.Error(), maxPublicErrorChars)
	case errors.Is(err, ErrPlanUnavailable):
		return "BATCH_IMAGE_PLAN_UNAVAILABLE", truncateText(err.Error(), maxPublicErrorChars)
	case errors.Is(err, ErrProviderNotConfigured):
		return "BATCH_IMAGE_PROVIDER_NOT_CONFIGURED", "no channel is configured to serve batch image requests right now"
	}
	var upstream *upstreamError
	if errors.As(err, &upstream) {
		return "BATCH_IMAGE_UPSTREAM_ERROR", truncateText(upstream.Error(), maxPublicErrorChars)
	}
	return "BATCH_IMAGE_ERROR", truncateText(err.Error(), maxPublicErrorChars)
}

// IsUpstreamError 报告 err 是不是一次上游失败（而不是我们自己的问题）。
//
// 【为什么需要这个判断】上游失败与内部 bug 在 HTTP 层必须是不同的状态码：
// 502 让客户端知道"重试可能有用、别来报 bug"；500 则意味着我们该修代码。
// 把两者混成 500 会让人白查很久。
func IsUpstreamError(err error) bool {
	var upstream *upstreamError
	return errors.As(err, &upstream)
}
