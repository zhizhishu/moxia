package requestaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

// AuditTimeout 审查调用超时（照 gpt-load internal/jev 默认 2s，工单口径）。
const AuditTimeout = 2 * time.Second

// decisionsRequest / decisionsResponse 是 OpenAI Decisions API 的最小形状
// （照 decisions-api-1128.md §1：POST /v1/decisions，字段 input+questions+model，
// predicate 题型返回答案概率）。只取需要的字段，其余原样忽略。
//
// 官方题目形状是 {name, type, instructions}：发 id/text 且缺 instructions 的题会被
// 上游拒（HTTP 400 unknown questions[].id）。题目用规则 ID 当 name、管理员自然语言
// 当 instructions；回包按 answers[].name 认题，也接受 legacy answers[].id，两者都
// 空且条数与题目数完全相等时才按题目顺序兜底。
type decisionsRequest struct {
	Model     string              `json:"model"`
	Input     string              `json:"input"`
	Questions []decisionsQuestion `json:"questions"`
}

type decisionsQuestion struct {
	Name         string `json:"name"`
	Type         string `json:"type"` // "predicate"
	Instructions string `json:"instructions"`
}

type DecisionUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	Details          struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	// Reported 标记上游响应里确实带了 usage 对象（含显式 0），
	// 与「响应缺 usage」区分；不参与 JSON 编解码。
	Reported bool `json:"-"`
}

type decisionsResponse struct {
	Usage   *moderationAPIUsage `json:"usage"`
	Answers []struct {
		Name        string   `json:"name"`
		ID          string   `json:"id"`
		Probability *float64 `json:"probability"`
	} `json:"answers"`
}

// AdmitAuditCall 预占并封存渠道额度。只在请求构造成功后、紧贴 Do 调用；
// 返回的 release 归还并发位，不退已封存的 RPM/TPM。
type AdmitAuditCall func(context.Context) (release func(), err error)

// ChannelResolver 提供渠道 base URL、凭据、HTTP 客户端和延迟准入回调。
type ChannelResolver func(ctx context.Context, channelID int, estInputTokens int64, fn func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error)) error

// oneShotClient 审查调用只发一次（Fusion 15:52 中-5）：不跟随重定向——重定向
// 会让「一次审查」变成多次上游请求，还把授权头带去别的 host。基于渠道客户端
// 拷贝一层 CheckRedirect，不改共享实例。
func oneShotClient(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	cp := *base
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

// MarshalDecisionsBody is the common wire contract for live audits and probes.
func MarshalDecisionsBody(upstreamModel string, sample []byte, questions []Question) ([]byte, error) {
	if upstreamModel == "" {
		return nil, errors.New("request audit model is required")
	}
	payload := decisionsRequest{
		Model:     upstreamModel,
		Input:     string(sample),
		Questions: make([]decisionsQuestion, len(questions)),
	}
	for i, q := range questions {
		payload.Questions[i] = decisionsQuestion{Name: q.RuleID, Type: "predicate", Instructions: q.Query}
	}
	return json.Marshal(payload)
}

// NewChannelDecisionsCaller 用 resolver 构造生产 caller；请求准备完毕才准入，
// Do 成败都按「上游尝试」记账，2 秒超时由本函数控制。
func NewChannelDecisionsCaller(resolve ChannelResolver) DecisionsCaller {
	return func(ctx context.Context, sc SampleContext, questions []Question) (map[string]float64, bool, error) {
		raw, err := MarshalDecisionsBody(sc.Model, sc.Sample, questions)
		if err != nil {
			return nil, false, err
		}
		var out map[string]float64
		dispatched := false
		call := func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error) {
			// pack-1128 审查 P3：超时壳从调用方 ctx 派生，不再 context.Background
			// 裸奔——下游断开/上游慢都能正确取消。
			timeout := sc.Timeout
			if timeout <= 0 {
				timeout = AuditTimeout
			}
			reqCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			targetURL, err := joinDecisionsURL(baseURL)
			if err != nil {
				return 0, err
			}
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(raw))
			if err != nil {
				return 0, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("User-Agent", model.DefaultGenericUA)
			client = oneShotClient(client)
			release, err := admit(reqCtx)
			if err != nil {
				return 0, err
			}
			defer release()
			resp, err := client.Do(req)
			// 已发出即计调用（Fusion 16:20 中-6）：超时/连接错也是一次真实上游尝试，
			// Called 必须在 timeout/非 200 时也是 true，不能只在成功路径记。
			dispatched = true
			if err != nil {
				return 0, err
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			if err != nil {
				return resp.StatusCode, err
			}
			if resp.StatusCode != http.StatusOK {
				return resp.StatusCode, fmt.Errorf("decisions upstream status %d", resp.StatusCode)
			}
			var parsed decisionsResponse
			if err := json.Unmarshal(data, &parsed); err != nil {
				return resp.StatusCode, fmt.Errorf("decisions response parse: %w", err)
			}
			if u := parsed.Usage.tokenUsage(); u != nil && sc.Usage != nil {
				*sc.Usage = DecisionUsage{
					InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
					CacheWriteTokens: u.CacheWriteTokens, Reported: true,
				}
				sc.Usage.Details.CachedTokens = u.CacheReadTokens
				sc.Usage.Details.CacheWriteTokens = u.CacheWriteTokens
			}
			out = make(map[string]float64, len(parsed.Answers))
			var seen map[string]bool
			if sc.strictScores {
				seen = make(map[string]bool, len(parsed.Answers))
			}
			for i, a := range parsed.Answers {
				// 认题优先 name（= 规则 ID），老上游只回 id 时退到 id。真实报文允许
				// name:null；此时只有答案条数与题目数完全相等才按顺序对齐，条数不等
				// 就宁可丢弃这条，绝不把概率记到别的规则头上。空白键一律跳过。
				key := strings.TrimSpace(a.Name)
				if key == "" {
					key = strings.TrimSpace(a.ID)
				}
				if key == "" && len(parsed.Answers) == len(questions) && strings.TrimSpace(questions[i].RuleID) != "" {
					// 非空白 RuleID 原样使用（不 TrimSpace）：调用方按 rule.ID 精确查表。
					key = questions[i].RuleID
				}
				if key == "" {
					continue
				}
				if sc.strictScores {
					duplicate := seen[key]
					seen[key] = true
					// A missing/null score or two competing answers is not a zero.
					if duplicate || a.Probability == nil || *a.Probability < 0 || *a.Probability > 1 {
						delete(out, key)
						continue
					}
				}
				var score float64 // Retain legacy decoding for unscoped callers.
				if a.Probability != nil {
					score = *a.Probability
				}
				out[key] = score
			}
			return resp.StatusCode, nil
		}
		estTokens := estInputTokens(len(raw))
		if err := resolve(ctx, sc.ChannelID, estTokens, call); err != nil {
			return nil, dispatched, err
		}
		// HTTP 200 但没有可用答案（answers 为空，或每条都认不出题被跳过）不是
		//「零风险」：必须报错并保留 dispatched，调用方才会记 unaudited + Reason，
		// 也绝不会把空答案缓存成一次审计通过。
		if len(out) == 0 {
			return nil, dispatched, fmt.Errorf("decisions call produced no answers")
		}
		return out, dispatched, nil
	}
}

func estInputTokens(bytesLen int) int64 {
	// 与 relay 的 len/4 估算同口径（feat/rpm-tpm 报告）。
	n := int64(bytesLen) / 4
	if n < 1 {
		n = 1
	}
	return n
}

// joinDecisionsURL 把 decisions 端点接到渠道 base_url 上：根、/v1、尾斜杠、完整端点
// （chat / responses / systemone / decisions / moderations）都由 auditEndpointURL 用
// xurl 的既有助手规整，不再自己按尾巴字符串拼（旧写法会把 /v1/decisions 叠两遍、把
// query 拼进路径）。错误是固定文案，不回显可能带凭据的 base_url。
func joinDecisionsURL(baseURL string) (string, error) {
	return auditEndpointURL(baseURL, "/v1/decisions")
}
