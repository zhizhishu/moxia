package relay

import (
	"encoding/json"
	"math"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
)

// D-IMG-P1-3：「有没有价」必须与计费同源（price.Priced），不能只看价库里有没有这个键。
// 旧口径 GetLLMPrice(...) != nil 把零值占位（DB 占位行或价库里的全 0 目录项）当成有价，
// 异步生图于是被受理后按 0 白送。
func TestImagesHaveUsablePriceMatchesBillingResolution(t *testing.T) {
	ctx := setupRelayErrorDB(t)

	// 1) 任何地方都没有价：无价。
	if imagesHaveUsablePrice("img-unpriced-nowhere-model") || imageModelPriced("img-unpriced-nowhere-model") {
		t.Fatal("a model with no price anywhere must not count as priced")
	}

	// 2) 非零 DB 价行（手动覆盖）：有价。
	if err := op.LLMCreate(dbmodel.LLMInfo{
		Name:     "img-priced-override-model",
		LLMPrice: dbmodel.LLMPrice{Input: 1, Output: 2},
	}, ctx); err != nil {
		t.Fatalf("create priced override: %v", err)
	}
	if !imagesHaveUsablePrice("img-priced-override-model") || !imageModelPriced("img-priced-override-model") {
		t.Fatal("a non-zero DB override must count as priced")
	}

	// 3) 全 0 的 DB 占位行、价库里也没有：仍是无价（占位不是价格）。
	if err := op.LLMCreate(dbmodel.LLMInfo{Name: "img-zero-placeholder-model"}, ctx); err != nil {
		t.Fatalf("create zero placeholder: %v", err)
	}
	if imagesHaveUsablePrice("img-zero-placeholder-model") || imageModelPriced("img-zero-placeholder-model") {
		t.Fatal("a zero DB placeholder row must not count as priced")
	}

	// 4) 价库里的**零值目录项**（预置价库中的 gpt-image-1.5 就是全 0）：GetLLMPrice 非 nil，
	//    但计费一分钱都收不到——这里正是旧 `!= nil` 口径的回归点。
	if zero := price.GetLLMPrice("gpt-image-1.5"); zero != nil && zero.IsZero() {
		if imagesHaveUsablePrice("gpt-image-1.5") || imageModelPriced("gpt-image-1.5") {
			t.Fatal("mere catalog presence with zero rates must not count as priced")
		}
	}

	// 5) 价库里的非零目录项：有价。
	if catalog := price.GetLLMPrice("gpt-4o"); catalog != nil && !catalog.IsZero() {
		if !imagesHaveUsablePrice("gpt-4o") {
			t.Fatal("a catalog-priced model must count as priced")
		}
	}

	// 6) 零 DB 占位行 + 价库有价：回落到价库，仍算有价（与 price.Priced 同一解析顺序）。
	price.SetLLMPrice("img-catalog-only-model", dbmodel.LLMPrice{Input: 5, Output: 30})
	t.Cleanup(func() { price.SetLLMPrice("img-catalog-only-model", dbmodel.LLMPrice{}) })
	if err := op.LLMCreate(dbmodel.LLMInfo{Name: "img-catalog-only-model"}, ctx); err != nil {
		t.Fatalf("create zero row for a catalog-priced model: %v", err)
	}
	if !imagesHaveUsablePrice("img-catalog-only-model") {
		t.Fatal("a zero placeholder row must fall through to the priced catalog")
	}
}

// P2-6（异步）：按张计费的任务也按**实际交付**张数结算，不把请求 n 的预扣吃死；
// 形状不认得时保持预扣（旧行为），已知零交付则全额退回。
func TestImageTaskSettlePerImageUsesDeliveredCount(t *testing.T) {
	snapshot := imageTaskSettleSnapshot(t, 0, 0)
	newTask := func(count int, cost float64, requestBody string) dbmodel.ImageTask {
		return dbmodel.ImageTask{
			Cost:            cost,
			BillingMode:     imageBillingModePerImage,
			ImageCount:      count,
			BillingSnapshot: snapshot,
			RequestBody:     requestBody,
		}
	}
	cases := []struct {
		name      string
		task      dbmodel.ImageTask
		body      string
		wantCost  float64
		wantDelta float64
	}{
		{
			"one of two delivered",
			newTask(2, 1.0, ""),
			`{"data":[{"url":"https://img/a.png"}]}`,
			0.5, -0.5,
		},
		{
			"both delivered",
			newTask(2, 1.0, ""),
			`{"data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}`,
			1.0, 0,
		},
		{
			"none delivered",
			newTask(2, 1.0, ""),
			`{"created":1,"data":[]}`,
			0, -1.0,
		},
		{
			"valid json without images is not a delivery",
			newTask(2, 1.0, ""),
			`{"created":1}`,
			0, -1.0,
		},
		{
			"fake base64 is not a delivery",
			newTask(2, 1.0, ""),
			`{"data":[{"b64_json":"!!!"}]}`,
			0, -1.0,
		},
		{
			"truncated body is not a delivery",
			newTask(2, 1.0, ""),
			`{"data":[{"b64_json":"AAAA`,
			0, -1.0,
		},
		{
			"more than requested is not charged extra",
			newTask(2, 1.0, ""),
			`{"data":[{"url":"https://img/a.png"},{"url":"https://img/b.png"},{"url":"https://img/c.png"}]}`,
			1.0, 0,
		},
		{
			"mixed items settle on the per-item count",
			newTask(3, 3.0, ""),
			`{"data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}`,
			2.0, -1.0,
		},
		{
			"top level url counts for async results",
			newTask(2, 1.0, ""),
			`{"url":"https://img/a.png"}`,
			0.5, -0.5,
		},
		{
			"requested count falls back to the stored request body",
			newTask(0, 1.0, `{"model":"img-task-settle-model","prompt":"p","n":2}`),
			`{"data":[{"url":"https://img/a.png"}]}`,
			0.5, -0.5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settlement := ImageTaskSettle(tc.task, []byte(tc.body))
			if math.Abs(settlement.Cost-tc.wantCost) > 1e-12 || math.Abs(settlement.Delta-tc.wantDelta) > 1e-12 {
				t.Fatalf("settlement = cost %v delta %v, want %v / %v", settlement.Cost, settlement.Delta, tc.wantCost, tc.wantDelta)
			}
			if math.Abs(settlement.snapshot.FinalOutputCost-tc.wantCost) > 1e-12 || settlement.snapshot.FinalInputCost != 0 {
				t.Fatalf("snapshot output cost = %v, want %v", settlement.snapshot.FinalOutputCost, tc.wantCost)
			}
		})
	}
}

// 按 token 计费不受按张结算影响：仍然用上游 usage × 冻结价。
func TestImageTaskSettleTokenModeUnchangedByDeliveredCount(t *testing.T) {
	task := dbmodel.ImageTask{
		Cost:            0,
		BillingMode:     imageBillingModeToken,
		ImageCount:      2,
		BillingSnapshot: imageTaskSettleSnapshot(t, 5, 40),
	}
	body := `{"data":[{"url":"https://img/a.png"}],"usage":{"input_tokens":1000,"output_tokens":4000}}`
	settlement := ImageTaskSettle(task, []byte(body))
	if settlement.usage == nil || settlement.usage.OutputTokenCount() != 4000 {
		t.Fatalf("usage = %+v, want output tokens 4000", settlement.usage)
	}
	want := (1000*5 + 4000*40) * 1e-6
	if math.Abs(settlement.Cost-want) > 1e-12 {
		t.Fatalf("token-priced settlement = %v, want %v (per-image delivered count must not touch it)", settlement.Cost, want)
	}
}

// imageTaskSettleSnapshot 是提交时冻结到任务行上的计费快照（按张结算只需要它能解开）。
func imageTaskSettleSnapshot(t *testing.T, input, output float64) string {
	t.Helper()
	raw, err := json.Marshal(dbmodel.AccessPlanBillingSnapshot{
		BillingModelName:  "img-task-settle-model",
		BaseInputPrice:    input,
		BaseOutputPrice:   output,
		DefaultMultiplier: 1,
		ModelMultiplier:   1,
		FinalMultiplier:   1,
	})
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return string(raw)
}
