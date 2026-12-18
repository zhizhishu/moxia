package model

import (
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/snapshot/channeltype"
)

// ChannelType is the persisted protocol identifier shared with outbound adapters.
type ChannelType = channeltype.ChannelType

const (
	ChannelTypeOpenAIChat     = channeltype.OpenAIChat
	ChannelTypeOpenAIResponse = channeltype.OpenAIResponse
	ChannelTypeAnthropic      = channeltype.Anthropic
	ChannelTypeGemini         = channeltype.Gemini
	// 4 is the permanently retired Volcengine slot.
	ChannelTypeOpenAIEmbedding  = channeltype.OpenAIEmbedding
	ChannelTypeCustomOpenAIChat = channeltype.CustomOpenAIChat
	ChannelTypeSystemOne        = channeltype.SystemOne
	ChannelTypeOpenAIDecisions  = channeltype.OpenAIDecisions
	ChannelTypeOpenAIModeration = channeltype.OpenAIModeration
)

type LLMPrice struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	// Optional USD per million tokens. Zero inherits the corresponding base rate.
	ImageInputPrice     float64 `json:"image_input_price,omitempty"`
	ImageCacheReadPrice float64 `json:"image_cache_read_price,omitempty"`
	ImageOutputPrice    float64 `json:"image_output_price,omitempty"`
	TextOutputPrice     float64 `json:"text_output_price,omitempty"`
	// Canonical JSON, only written via the library sync, never a manual price form.
	ContextRates string `json:"-" gorm:"type:text"`

	// PerCall 是**每次调用**的单价（按次计费，不按 token）。
	//
	// 为什么需要它：视频生成（/v1/videos）上游按"生成一条片子"收费，响应体里
	// 根本没有任何 token 用量（只有 task_id），所以按 Input/Output 单价计费的结果
	// 恒为 0 —— 这是本项目最贵的端点，却是唯一完全免费的：余额不动、月卡不动、
	// 单 key 的 MaxCost 也不动，持任意 key 可无限刷。
	//
	// 语义与默认值：
	//   - 0 = **不启用按次计费**（默认）。存量模型的价格行不会因此改变账单。
	//   - > 0 = 每成功调用一次收这么多（单位与 Input/Output 一致：每百万 token 的
	//     计价基准，这里是"每次"的绝对金额，由管理员按上游成本自行填写）。
	//
	// 只对真正"一次交付一个成品"的端点生效（目前是视频创建成功），
	// 不参与 LLM 聊天的 token 计费。
	PerCall float64 `json:"per_call"`
}

// IsZero reports whether the price carries no billable rate at all. A zero LLMInfo row is a
// placeholder (created when a model is added before it had a catalog price), not a deliberate
// free price, so callers use this to fall through to the models.dev catalog instead of
// billing the model at 0 forever.
func (p LLMPrice) IsZero() bool {
	return p.TokenPriceIsZero() && p.PerCall == 0
}

// SameTokenPrice compares the base rates and the context schedule. PerCall is
// left out on purpose: the price library (models.dev) never has a per-call price, so the
// library sync compares and writes token rates only and never touches PerCall.
func (p LLMPrice) SameTokenPrice(o LLMPrice) bool {
	return priceNearlyEqual(p.Input, o.Input) && priceNearlyEqual(p.Output, o.Output) &&
		priceNearlyEqual(p.CacheRead, o.CacheRead) && priceNearlyEqual(p.CacheWrite, o.CacheWrite) &&
		priceNearlyEqual(p.ImageInputPrice, o.ImageInputPrice) && priceNearlyEqual(p.ImageCacheReadPrice, o.ImageCacheReadPrice) &&
		priceNearlyEqual(p.ImageOutputPrice, o.ImageOutputPrice) && priceNearlyEqual(p.TextOutputPrice, o.TextOutputPrice) &&
		p.ContextRates == o.ContextRates
}

// ContextRate is one whole-request price above a strict prompt threshold.
// Unverified schedules remain visible to admins but cannot affect billing.
type ContextRate struct {
	Over        int64 `json:"over"`
	FullRequest bool  `json:"full_request"`
	LLMPrice
}

func EncodeContextRates(rates []ContextRate) string {
	if len(rates) == 0 {
		return ""
	}
	raw, _ := json.Marshal(rates)
	return string(raw)
}

func (p LLMPrice) Rates() []ContextRate {
	var rates []ContextRate
	if p.ContextRates != "" && json.Unmarshal([]byte(p.ContextRates), &rates) != nil {
		return nil
	}
	return rates
}

func (p LLMPrice) ForPrompt(tokens int64) LLMPrice {
	if p.PerCall != 0 || tokens <= 0 {
		return p
	}
	for _, rate := range p.Rates() {
		if rate.FullRequest && tokens > rate.Over {
			p = rate.LLMPrice
		}
	}
	return p
}

// TokenPriceIsZero reports whether none of the token rates is set.
func (p LLMPrice) TokenPriceIsZero() bool {
	return p.Input == 0 && p.Output == 0 && p.CacheRead == 0 && p.CacheWrite == 0 &&
		p.ImageInputPrice == 0 && p.ImageCacheReadPrice == 0 && p.ImageOutputPrice == 0 && p.TextOutputPrice == 0
}

func priceNearlyEqual(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-9
}

// Where a price row's token rates come from.
//
//   - LLMSourceLibrary: follows the price library (models.dev). The library sync may
//     rewrite its token rates.
//   - LLMSourceManual: an admin typed these rates. The automatic sync never touches it;
//     the manual preview lists it unticked.
//   - "" (legacy): a row from before sources existed. It is classified on the next
//     successful library fetch: equal to the library or zero becomes library, anything
//     else becomes manual.
//
// "No price" (没价) is not stored: it is a library row whose token rates are zero while
// the library has no price for it either, so it bills at 0.
const (
	LLMSourceLibrary = "library"
	LLMSourceManual  = "manual"
)

type LLMInfo struct {
	Name string `json:"name" gorm:"primaryKey;not null"`
	LLMPrice
	Source string `json:"source" gorm:"not null;default:''"`
}

type LLMChannel struct {
	Name        string      `json:"name"`
	Enabled     bool        `json:"enabled"`
	ChannelID   int         `json:"channel_id"`
	ChannelName string      `json:"channel_name"`
	ChannelType ChannelType `json:"channel_type"`
}

type GeminiModel struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
}

type GeminiModelList struct {
	Models        []GeminiModel `json:"models"`
	NextPageToken string        `json:"nextPageToken"`
}

type OpenAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int    `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type OpenAIModelList struct {
	Object string        `json:"object"`
	Data   []OpenAIModel `json:"data"`
}
type AnthropicModel struct {
	ID          string `json:"id"`
	CreatedAt   string `json:"created_at"`
	DisplayName string `json:"display_name"`
	Type        string `json:"type"`
}

type AnthropicModelList struct {
	Data    []AnthropicModel `json:"data"`
	FirstID string           `json:"first_id"`
	HasMore bool             `json:"has_more"`
	LastID  string           `json:"last_id"`
}
