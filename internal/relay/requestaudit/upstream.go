package requestaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// AuditTimeout 审查调用超时（照 gpt-load internal/jev 默认 2s，工单口径）。
const AuditTimeout = 2 * time.Second

// decisionsRequest / decisionsResponse 是 OpenAI Decisions API 的最小形状
// （照 decisions-api-1128.md §1：POST /v1/decisions，字段 input+questions+model，
// predicate 题型返回答案概率）。只取需要的字段，其余原样忽略。
type decisionsRequest struct {
	Model     string              `json:"model"`
	Input     string              `json:"input"`
	Questions []decisionsQuestion `json:"questions"`
}

type decisionsQuestion struct {
	ID   string `json:"id"`
	Type string `json:"type"` // "predicate"
	Text string `json:"text"`
}

type decisionsResponse struct {
	Answers []struct {
		ID          string  `json:"id"`
		Probability float64 `json:"probability"`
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

// NewChannelDecisionsCaller 用 resolver 构造生产 caller；请求准备完毕才准入，
// Do 成败都按「上游尝试」记账，2 秒超时由本函数控制。
func NewChannelDecisionsCaller(resolve ChannelResolver) DecisionsCaller {
	return func(ctx context.Context, sc SampleContext, questions []Question) (map[string]float64, bool, error) {
		payload := decisionsRequest{
			Model:     sc.Model,
			Input:     string(sc.Sample),
			Questions: make([]decisionsQuestion, len(questions)),
		}
		for i, q := range questions {
			payload.Questions[i] = decisionsQuestion{ID: q.RuleID, Type: "predicate", Text: q.Query}
		}
		// 无默认兜底（用户 11-28 14:21）：模型为空 = 配置未选齐，直接报错按未审查处理，
		// 绝不回落隐藏默认（原 gpt-6-luna 兜底已按用户拍板删除）。
		if payload.Model == "" {
			return nil, false, errors.New("request audit model is required")
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, false, err
		}
		var out map[string]float64
		dispatched := false
		call := func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error) {
			// pack-1128 审查 P3：超时壳从调用方 ctx 派生，不再 context.Background
			// 裸奔——下游断开/上游慢都能正确取消。
			reqCtx, cancel := context.WithTimeout(ctx, AuditTimeout)
			defer cancel()
			url := joinDecisionsURL(baseURL)
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(raw))
			if err != nil {
				return 0, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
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
			out = make(map[string]float64, len(parsed.Answers))
			for _, a := range parsed.Answers {
				out[a.ID] = a.Probability
			}
			return resp.StatusCode, nil
		}
		estTokens := estInputTokens(len(raw))
		if err := resolve(ctx, sc.ChannelID, estTokens, call); err != nil {
			return nil, dispatched, err
		}
		if out == nil {
			return nil, dispatched, fmt.Errorf("decisions call produced no verdicts")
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

func joinDecisionsURL(baseURL string) string {
	// 简化拼法：base_url 尾斜杠裁掉后接 /v1/decisions；渠道 base_url 已含 /v1 的
	// 情况由 relay 层 resolver 负责规整（与 raw_protocol 的 JoinOpenAIPath 同语义，
	// 那里对 systemone/decisions 的拼接规则见 raw_protocol.go:836-862）。
	base := baseURL
	for len(base) > 0 && base[len(base)-1] == '/' {
		base = base[:len(base)-1]
	}
	if len(base) >= 3 && base[len(base)-3:] == "/v1" {
		return base + "/decisions"
	}
	return base + "/v1/decisions"
}
