package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
)

// 生图计费口径（同步 /v1/images/* 与异步 /v1/images/*/async 共用这一份）。
//
// 照抄的行业做法：
//   - new-api（relay/helper/price.go ModelPriceHelper / ModelPriceHelperPerCall，
//     service/image_billing.go PrepareImageBillingForRequest）：模型配了固定价
//     （ModelPrice）就按「单价 × 张数 n × 分组倍率」收，不再看 token；没配固定价就按
//     倍率（token）算。两样都没配 → 拒绝（"model price not configured"），只有
//     自用模式才放行。
//   - sub2api（service/gateway_usage_billing.go calculateImageCost）：配了按张价就按
//     「张数 × 单价」，否则按上游回的 token 用量算。
//   - one-api（relay/controller/image.go）：同样是「单价 × n」。
//
// 落到 octopus 的价格行（model.LLMPrice）上就是：
//   - PerCall > 0 → 按张：PerCall × **实际交付张数** × 访问计划倍率，token 用量只做展示
//     （同步按交付计数，异步按结果 data[] 结算；已知零交付时零元，不是按请求 n 硬收）；
//   - 否则 → 按 token：上游 usage × Input/Output/Cache 单价 × 倍率（同步路径原有算法）。

// imageBillingModePerImage / imageBillingModeToken 是异步任务行上冻结的计费方式。
// 空值 = 改动前提交的存量任务：只认提交时的预扣，不做差额结算。
const (
	imageBillingModePerImage = "per_image"
	imageBillingModeToken    = "token"
)

// imageRequestCountMax 是防呆上限（不是出站上限：/v1/images/* 的 n 在解析阶段就被
// imagesOutboundMaxN 卡住，异步结果与存量请求体也用这个上限防“一个离谱数字把单价
// 乘到天上去”）。
const imageRequestCountMax = 128

// imageRequestCount 读请求里的 n（要生成几张图），缺省/非法一律按 1。
func imageRequestCount(payload map[string]any) int {
	if payload == nil {
		return 1
	}
	return imageCountFromValue(payload["n"])
}

func imageCountFromValue(v any) int {
	n := 1
	switch vv := v.(type) {
	case float64:
		n = int(vv)
	case int:
		n = vv
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(vv)); err == nil {
			n = parsed
		}
	case json.Number:
		if parsed, err := vv.Int64(); err == nil {
			n = int(parsed)
		}
	}
	if n < 1 {
		return 1
	}
	if n > imageRequestCountMax {
		return imageRequestCountMax
	}
	return n
}

// imagePerImagePrice 返回计费模型的按张单价（0 = 没配按张价）。
func imagePerImagePrice(billingModel string) float64 {
	p := price.GetLLMPrice(billingModel)
	if p == nil || p.PerCall <= 0 {
		return 0
	}
	return p.PerCall
}

// imagesHaveUsablePrice 报告计费模型是不是真会收到钱（D-IMG-P1-3）。
//
// 判据必须与计费同源：price.Priced 走的就是 GetLLMPrice 的解析顺序（非零 DB 价行优先，
// 否则回落内置/远端价库，含 vendor 前缀回落），再问「有没有任何非零费率」。
// 旧口径 `GetLLMPrice(...) != nil` 只看价库里**有没有这个键**，所以目录里的零值占位
// （如预置价库里的 gpt-image-1.5）也会被当成「有价」，异步生图被受理后按 0 白送。
func imagesHaveUsablePrice(billingModel string) bool {
	return price.Priced(billingModel)
}

// imageModelPriced 保留旧名（异步提交路径与 imageTaskBillingPlan 在用）：语义已改为
// 「有可用价格」，与 imagesHaveUsablePrice / price.Priced 同一判据。
func imageModelPriced(billingModel string) bool {
	return imagesHaveUsablePrice(billingModel)
}

// imagePerImageCost = 单价 × 张数 × 访问计划倍率。
func imagePerImageCost(unit float64, count int, snapshot model.AccessPlanBillingSnapshot) float64 {
	if unit <= 0 {
		return 0
	}
	if count < 1 {
		count = 1
	}
	multiplier := snapshot.FinalMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	return unit * float64(count) * multiplier
}

// applyPerImageCost 把一条已经有 token 用量（或没有）的计费快照改写成「按张」：
// 费用全部落在 FinalOutputCost / OutputCost 上，token 数保留只做展示。
func applyPerImageCost(snapshot *model.AccessPlanBillingSnapshot, stats *model.StatsMetrics, cost float64) {
	snapshot.FinalInputCost = 0
	snapshot.FinalCacheReadCost = 0
	snapshot.FinalCacheWriteCost = 0
	snapshot.FinalOutputCost = cost
	stats.InputCost = 0
	stats.OutputCost = cost
}

// ApplyImagePricing 在同步生图成功后按统一口径定价：配了按张价就按张收，
// 否则保持 SetUsageFromImages 算出来的 token 费用。count 返回请求的张数 n
// （只在真要按张收时才调用：multipart 要把请求体再读一遍才拿得到 n）。
func (m *imagesRelayMetrics) ApplyImagePricing(actualModel string, count func() int) {
	if m == nil {
		return
	}
	snapshot := m.currentBillingSnapshot(actualModel)
	unit := imagePerImagePrice(snapshot.BillingModelName)
	if unit <= 0 {
		return
	}
	n := 1
	if count != nil {
		n = count()
	}
	applyPerImageCost(&snapshot, &m.Stats, imagePerImageCost(unit, n, snapshot))
	m.BillingSnapshot = snapshot
}

// ApplyDeliveredImagePricing 是同步生图成功时的定价入口（P2-6）：配了按张价就按
// 「单价 × **可举证的实际交付**张数 × 倍率」收，不是请求的 n。
//
// 证据制：upstream 截断/非法/空/B 错误体/没有任何可举证的图 → 0 张 → 按张价一分不收，
// 绝不退回请求 n（一旦退回，“2xx 错误体也按 n 收费”那个旧缺陷会原样回来）。
// token 计费不受影响（usage × 冻结价照旧）。
func (m *imagesRelayMetrics) ApplyDeliveredImagePricing(actualModel string) {
	if m == nil {
		return
	}
	if m.deliveredImages <= 0 {
		// 没有任何可举证的交付：按张价时零元成交。
		snapshot := m.currentBillingSnapshot(actualModel)
		if imagePerImagePrice(snapshot.BillingModelName) > 0 {
			applyPerImageCost(&snapshot, &m.Stats, 0)
			m.BillingSnapshot = snapshot
		}
		return
	}
	m.ApplyImagePricing(actualModel, func() int { return m.deliveredImages })
}

// imageModelPriceNotConfiguredMessage 是异步生图遇到没价模型时给客户端的说明。
// 照 new-api 的 relay.model_price_not_configured：说清是哪个模型、找谁解决。
func imageModelPriceNotConfiguredMessage(modelName string) string {
	return fmt.Sprintf("模型 %s 还没有配置价格，不能提交异步生图任务，请联系管理员在模型价格里填写 token 价或按次价；"+
		"model %s has no price configured, so async image tasks are not available for it. "+
		"Please ask the administrator to set a token price or a per-call price.", modelName, modelName)
}

// multipartImageCount 从 multipart 请求体里读 n（edits 走 multipart）。读不到按 1。
func multipartImageCount(bc *bodycache.BodyCache, boundary string) int {
	if bc == nil || boundary == "" {
		return 1
	}
	r, err := bc.NewReader()
	if err != nil {
		return 1
	}
	defer r.Close()
	mr := multipart.NewReader(r, boundary)
	for {
		part, err := mr.NextPart()
		if err != nil {
			// io.EOF = 没有 n 字段；其它错误 = 读不下去。两种都按默认 1 张。
			return 1
		}
		if part.FormName() == "n" {
			b, _ := io.ReadAll(io.LimitReader(part, 16))
			_ = part.Close()
			return imageCountFromValue(string(b))
		}
		_, _ = io.Copy(io.Discard, part)
		_ = part.Close()
	}
}

// ImageTaskSettlement 是一条异步生图任务完成时的最终价格。
type ImageTaskSettlement struct {
	// Cost 是这一单最终收的钱（写回 image_tasks.cost，进日志）。
	Cost float64
	// Delta = Cost - 提交时的预扣：> 0 补扣，< 0 退回，0 不动钱。
	Delta float64

	usage       *imagesUsage
	snapshot    model.AccessPlanBillingSnapshot
	hasSnapshot bool
}

// ImageTaskSettle 按任务行上冻结的计费口径算出最终价格（纯计算，不动钱）。
// body 是上游原始响应（用量从里面的 usage 读，b64 图像数据不会被整体解析）。
//
// 与 new-api service/task_polling.go settleTaskBillingOnComplete 同一套规则：
//   - 按张（per_image）：**按可举证的实际交付张数结算**（P2-6，new-api 的 PerCallBilling
//     直接跳过差额结算，这里补上）：预扣是按请求 n 收的，回包里数得出 m 张就按 m 结；
//     数不出任何图（截断/非法/空/错误体/假 b64）就按 0 张退全款——一律不拿请求 n 当交付；
//     多交不额外加价（预扣就是这单的额度上限）；
//   - 按 token：用上游回的 usage 重算（new-api：RecalculateTaskQuotaByTokens），
//     与预扣的差额补扣或退回；上游没回 usage 就只能按 0 收，并在日志里标「上游没给用量」，
//     与同步图片同一口径；
//   - 存量任务（BillingMode 为空）：只认预扣，不结算。
func ImageTaskSettle(task model.ImageTask, body []byte) ImageTaskSettlement {
	s := ImageTaskSettlement{Cost: task.Cost}
	scanner := newUsageScannerT2()
	scanner.Feed(body)
	s.usage = scanner.Usage()

	if strings.TrimSpace(task.BillingSnapshot) != "" {
		if err := json.Unmarshal([]byte(task.BillingSnapshot), &s.snapshot); err == nil {
			s.hasSnapshot = true
		}
	}

	switch task.BillingMode {
	case imageBillingModeToken:
		if !s.hasSnapshot {
			// 冻结的价丢了（不该发生）：宁可不改账，也不拿现价瞎算。
			return s
		}
		if s.usage != nil {
			applyImagesUsageCost(&s.snapshot, s.usage)
		}
		s.Cost = s.snapshot.FinalInputCost + s.snapshot.FinalOutputCost + s.snapshot.FinalCacheReadCost + s.snapshot.FinalCacheWriteCost
		s.Delta = s.Cost - task.Cost
	case imageBillingModePerImage:
		// 预扣 = 单价 × 请求 n × 倍率，所以「单价 × 倍率」由 预扣/请求 n 反推；
		// 请求 n 优先取任务行冻结的 ImageCount，存量行没有就回到预设的 RequestBody。
		// 交付数按结果回包的 data[] 逐项举证（同同步口径）；异步结果校验器本身把顶层
		// url/b64 也当交付（imageTaskURLFromPayload），所以这里允许顶层单图，不能把已被
		// 受理为成功的任务反过来全额退款。数不出任何图就按 0 张退全款；m<请求 n 退 (n-m) 张，
		// 多交不额外加价（预扣就是这单的额度上限）。
		if requested, ok := imagesRequestedTaskCount(task); ok {
			if delivered := imagesJSONImageCount(body, true); delivered < requested {
				s.Cost = task.Cost * float64(delivered) / float64(requested)
				s.Delta = s.Cost - task.Cost
			}
		}
		if s.hasSnapshot {
			stats := model.StatsMetrics{}
			applyPerImageCost(&s.snapshot, &stats, s.Cost)
		}
	}
	return s
}

// imagesRequestedTaskCount 读异步任务提交时冻结的请求张数 n（ImageCount，存量行回落到
// 落库的 request_body）。两者都拿不到就不结算（保持预扣）。
func imagesRequestedTaskCount(task model.ImageTask) (int, bool) {
	if task.ImageCount > 0 {
		return task.ImageCount, true
	}
	payload, _, _, err := parseJSONModelAndStreamBytes([]byte(task.RequestBody))
	if err != nil || payload == nil {
		return 0, false
	}
	return imageRequestCount(payload), true
}

// Charge 把差额落到用户账上（补扣或退回）。只能由赢得终态 CAS 的那一方调用一次。
func (s ImageTaskSettlement) Charge(ctx context.Context, userID int) error {
	switch {
	case s.Delta > 0:
		return op.UserRecordUsage(userID, s.Delta, ctx)
	case s.Delta < 0:
		return op.UserRefundUsage(userID, -s.Delta, ctx)
	default:
		return nil
	}
}
