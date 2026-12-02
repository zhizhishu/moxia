package op

import (
	"encoding/json"
	"strconv"
	"strings"
)

// 日志被动探针：在**已有业务日志**上做零上游请求的硬事实校验。
//
// 设计边界（与既有被动观察一致，不放松）：
//   - 不新增任何上游请求，不读整段正文之外的东西，不复制业务正文进结论；
//   - 只产出"对不上的地方"，不产出"这是正品"；没有 verification/passed 枚举；
//   - 账算得平不等于模型真，只是"这一条没有可指出的矛盾"。
//
// 为什么这些检查值得做（参考项目读码结论）：
//   中转最常见的两类问题是"多收钱"和"换后端"。前者几乎总会在 token 三个数字上
//   留下加减法级别的痕迹；后者会在分词器口径上留下跨厂商的系统性偏差。
//   两者都不需要给上游发任何试探请求——用已经流过的流量就能算。

// replyOutputTokenDetails 是 usage 里"输出 token 明细"两种写法共用的形状：内部归一化
// 后叫 completion_tokens_details，Responses 原始报文里叫 output_tokens_details
// （transformer/outbound/openai 会把后者折进前者，但日志里两种都出现过，读时都认）。
//
// 字段用指针：**字段缺失与显式 0 必须分开**。显式 0 是"上游报了，但这次没推理"，
// 缺失才是"没报"；两者对分母的处理不同（前者不扣，后者跳过并说明）。
type replyOutputTokenDetails struct {
	ReasoningTokens          *int `json:"reasoning_tokens"`
	AudioTokens              *int `json:"audio_tokens"`
	AcceptedPredictionTokens *int `json:"accepted_prediction_tokens"`
	RejectedPredictionTokens *int `json:"rejected_prediction_tokens"`
}

// replyUsageNumbers 是落库响应正文里 usage 的原样数字。只读报文自己的字段，
// 不读 relay 本地算出来的任何总数（那是我们自己的数，不是上游自报）。
//
// 各字段**独立解析**（见 parseReplyUsageNumbers）：上游把别的字段写成字符串/
// 非法值时，不许连累 reasoning 明细的读取。
type replyUsageNumbers struct {
	PromptTokens            int
	CompletionTokens        int
	OutputTokens            int
	TotalTokens             int
	CompletionTokensDetails *replyOutputTokenDetails
	OutputTokensDetails     *replyOutputTokenDetails
}

// parseReplyUsageNumbers 取 usage；第二个返回值表示"真的读到 usage 了"。
//
// 每个字段单独宽松解：数字就是数字，字符串里是整数的也认（很多网关把 token 数
// 封在字符串里），其它一律当"没有这个数"→ 0。这样 total_tokens 乱写也不会把
// completion_tokens_details.reasoning_tokens:800 一起拖掉。
func parseReplyUsageNumbers(body string) (replyUsageNumbers, bool) {
	if strings.TrimSpace(body) == "" {
		return replyUsageNumbers{}, false
	}
	var top struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &top); err != nil || !rawJSONPresent(top.Usage) {
		return replyUsageNumbers{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(top.Usage, &fields); err != nil {
		return replyUsageNumbers{}, false
	}
	var out replyUsageNumbers
	out.PromptTokens = rawJSONInt(fields["prompt_tokens"])
	out.CompletionTokens = rawJSONInt(fields["completion_tokens"])
	out.OutputTokens = rawJSONInt(fields["output_tokens"])
	out.TotalTokens = rawJSONInt(fields["total_tokens"])
	out.CompletionTokensDetails = rawDetailObject(fields["completion_tokens_details"])
	out.OutputTokensDetails = rawDetailObject(fields["output_tokens_details"])
	return out, true
}

// rawJSONInt 宽松地把一段 RawMessage 读成 int：数字直接读，字符串里是整数的也认，
// 其它（null / 布尔 / 物体 / 乱写）一律当"没有这个数"→ 0。
func rawJSONInt(raw json.RawMessage) int {
	if !rawJSONPresent(raw) {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return v
		}
	}
	return 0
}

// rawDetailObject 把一个 details 对象读成指针字段：字段缺失就是 nil（与显式 0 区分）。
func rawDetailObject(raw json.RawMessage) *replyOutputTokenDetails {
	if !rawJSONPresent(raw) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	d := &replyOutputTokenDetails{}
	if v, ok := fields["reasoning_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.ReasoningTokens = &n
	}
	if v, ok := fields["audio_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.AudioTokens = &n
	}
	if v, ok := fields["accepted_prediction_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.AcceptedPredictionTokens = &n
	}
	if v, ok := fields["rejected_prediction_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.RejectedPredictionTokens = &n
	}
	return d
}

// detailField 在两种明细对象里找同一个字段：completion_tokens_details 优先，但它
// 缺这个字段时不能挡住 output_tokens_details 里的显式值（Responses 形状可能只写后者，
// 而一个空的 completion_tokens_details 对象也是合法的报文形状）。
func (u replyUsageNumbers) detailField(name string) *int {
	for _, d := range []*replyOutputTokenDetails{u.CompletionTokensDetails, u.OutputTokensDetails} {
		if d == nil {
			continue
		}
		switch name {
		case "reasoning_tokens":
			if d.ReasoningTokens != nil {
				return d.ReasoningTokens
			}
		case "audio_tokens":
			if d.AudioTokens != nil {
				return d.AudioTokens
			}
		case "accepted_prediction_tokens":
			if d.AcceptedPredictionTokens != nil {
				return d.AcceptedPredictionTokens
			}
		case "rejected_prediction_tokens":
			if d.RejectedPredictionTokens != nil {
				return d.RejectedPredictionTokens
			}
		}
	}
	return nil
}
