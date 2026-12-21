package relay

import (
	"fmt"
	"math"
	"math/big"
	"math/rand"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	tm "github.com/zhizhishu/moxia/internal/transformer/model"
)

// The oracle counts disjoint token buckets in quarter-dollar rates per
// million. The two independently generated multipliers are hundredths.
func modalAmount(quarterUnits, plan100, model100 int64) *big.Rat {
	return big.NewRat(quarterUnits*plan100*model100, 4*10_000*1_000_000)
}

func checkModalAmount(t *testing.T, i int, label string, got float64, exact *big.Rat) {
	t.Helper()
	want, _ := exact.Float64()
	if math.IsNaN(got) || math.IsInf(got, 0) || got < 0 || math.Abs(got-want) > math.Max(1e-12, math.Abs(want)*1e-12) {
		t.Fatalf("seed=505021 sample=%d %s: got=%.13g want=%s", i, label, got, exact.RatString())
	}
}

func TestModalTextOnlyOutputRateRegression(t *testing.T) {
	s := model.AccessPlanBillingSnapshot{FinalMultiplier: 1, FinalOutputCost: 80e-6}
	p := model.LLMPrice{Output: 8, TextOutputPrice: 3}
	applyImageRates(&s, p, imageModalities{outputText: 10}, 0, 0, 10, false)
	checkModalAmount(t, -1, "text only", s.FinalOutputCost, big.NewRat(30, 1_000_000))
}

func TestModalLedgerProperty(t *testing.T) {
	const seed = 505021
	r := rand.New(rand.NewSource(seed))
	names := make([]string, 16)
	// Use private test-only catalog names; no fetch or account is involved.
	for bits := range names {
		name := fmt.Sprintf("modal-ledger-fixture-%02d", bits)
		names[bits] = name
		p := model.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3}
		if bits&1 != 0 {
			p.ImageInputPrice = 5.25
		}
		if bits&2 != 0 {
			p.ImageCacheReadPrice = 2.5
		}
		if bits&4 != 0 {
			p.ImageOutputPrice = 12.75
		}
		if bits&8 != 0 {
			p.TextOutputPrice = 3.5
		}
		price.SetLLMPrice(name, p)
		t.Cleanup(func() { price.SetLLMPrice(name, model.LLMPrice{}) })
	}
	var ratesSeen [16]bool
	var detailsSeen [6]int
	for i := 0; i < 1600; i++ {
		bits := i % 16
		ratesSeen[bits] = true
		detail := (i / 16) % len(detailsSeen)
		detailsSeen[detail]++
		gen := func() int64 { return int64(1 + r.Intn(80)) }
		plain, imageIn, readText, readImg, write := gen(), gen(), gen(), gen(), gen()
		imgOut, textOut, thought := gen(), gen(), gen()
		separate, parallel := r.Intn(2) == 0, r.Intn(2) == 0
		// A reported zero is not the same thing as an unknown cache split.
		if detail == 5 {
			readImg = 0
		}
		read := readText + readImg
		out := imgOut + textOut + thought
		u := tm.Usage{
			PromptTokens: plain + imageIn, CacheCreationInputTokens: write,
			PromptTokensDetails: &tm.PromptTokensDetails{CachedTokens: read},
			CompletionTokens:    out, SeparateCacheInputTokens: separate,
			CompletionTokensDetails: &tm.CompletionTokensDetails{ReasoningTokens: thought},
			SeparateReasoningTokens: parallel,
		}
		reportImg := imageIn
		if !separate {
			u.PromptTokens += read + write
			reportImg += readImg
		}
		reportText := textOut + thought
		if parallel {
			u.CompletionTokens -= thought
			reportText -= thought
		}
		count := func(m string, n int64) tm.ModalityTokenCount {
			return tm.ModalityTokenCount{Modality: m, TokenCount: n}
		}
		u.PromptModalityTokenDetails = []tm.ModalityTokenCount{count("IMAGE", reportImg), count("CACHED_IMAGE", readImg)}
		u.CompletionModalityTokenDetails = []tm.ModalityTokenCount{count("TEXT", reportText), count("IMAGE", imgOut)}
		measuredIn, measuredRead, measuredImg, measuredText := imageIn, readImg, imgOut, textOut+thought
		switch detail {
		case 1: // no named modality buckets, only separately reported thoughts are measured
			u.PromptModalityTokenDetails, u.CompletionModalityTokenDetails = nil, nil
			measuredIn, measuredRead, measuredImg, measuredText = 0, 0, 0, 0
			if parallel {
				measuredText = thought
			}
		case 2: // unknown mixed cache composition and only part of the output is identified
			u.PromptModalityTokenDetails = []tm.ModalityTokenCount{count("IMAGE", reportImg)}
			measuredRead = 0
			if !separate {
				measuredIn = 0
			}
			u.CompletionModalityTokenDetails = []tm.ModalityTokenCount{count("TEXT", 1)}
			measuredImg, measuredText = 0, 1
			if parallel {
				measuredText += thought
			}
		case 3: // excess detail can replace, but cannot create, billable output
			u.CompletionModalityTokenDetails = []tm.ModalityTokenCount{count("IMAGE", out+17), count("TEXT", out+3)}
			measuredImg, measuredText = out, 0
		case 4: // split fragments, unknown modality, and order are immaterial
			u.CompletionModalityTokenDetails = []tm.ModalityTokenCount{
				count("IMAGE", 1), count("other", 771), count("text", reportText), count("image", imgOut-1),
			}
		}
		plan100, model100 := int64(1+r.Intn(300)), int64(1+r.Intn(300))
		name := names[bits]
		m := RelayMetrics{RequestModel: name, AccessPlan: &model.AccessPlan{BillingProfile: &model.AccessBillingProfile{
			DefaultMultiplier: float64(plan100) / 100,
			ModelRules:        []model.AccessBillingModelRule{{ModelName: name, Enabled: true, Multiplier: float64(model100) / 100}},
		}}}
		s := m.buildBillingSnapshot(name, &u)
		inRate, readRate, imgRate, txtRate := int64(8), int64(4), int64(32), int64(32)
		if bits&1 != 0 {
			inRate = 21
		}
		if bits&2 != 0 {
			readRate = 10
		}
		if bits&4 != 0 {
			imgRate = 51
		}
		if bits&8 != 0 {
			txtRate = 14
		}
		components := []struct {
			label string
			got   float64
			units int64
		}{
			{"input", s.FinalInputCost, (plain+imageIn-measuredIn)*8 + measuredIn*inRate},
			{"cache read", s.FinalCacheReadCost, (read-measuredRead)*4 + measuredRead*readRate},
			{"cache write", s.FinalCacheWriteCost, write * 12},
			{"output", s.FinalOutputCost, (out-measuredImg-measuredText)*32 + measuredImg*imgRate + measuredText*txtRate},
		}
		var units int64
		var total float64
		for _, c := range components {
			checkModalAmount(t, i, c.label, c.got, modalAmount(c.units, plan100, model100))
			units += c.units
			total += c.got
		}
		checkModalAmount(t, i, "total", total, modalAmount(units, plan100, model100))
	}
	for k, ok := range ratesSeen {
		if !ok {
			t.Fatalf("missing rate mask %d", k)
		}
	}
	for k, n := range detailsSeen {
		if n == 0 {
			t.Fatalf("missing detail shape %d", k)
		}
	}
}

func TestModalTierAliasProperty(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const short = "modal-tier-short-fixture"
	base := model.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3}
	tier := model.LLMPrice{Input: 4, Output: 12, CacheRead: 2, CacheWrite: 6}
	withSchedule := func(approved bool) model.LLMPrice {
		p := base
		p.ContextRates = model.EncodeContextRates([]model.ContextRate{{Over: 272000, FullRequest: approved, LLMPrice: tier}})
		return p
	}
	for _, row := range []model.LLMInfo{
		{Name: short, Source: model.LLMSourceLibrary, LLMPrice: withSchedule(true)},
		{Name: short + "-review", Source: model.LLMSourceLibrary, LLMPrice: withSchedule(false)},
		{Name: "manual/" + short, Source: model.LLMSourceManual, LLMPrice: withSchedule(true)},
		{Name: "per-call/" + short, Source: model.LLMSourceLibrary, LLMPrice: func() model.LLMPrice {
			p := withSchedule(true)
			p.PerCall = 0.75
			return p
		}()},
		{Name: short + "-conflict", Source: model.LLMSourceLibrary, LLMPrice: func() model.LLMPrice {
			p := base
			p.ContextRates = model.EncodeContextRates([]model.ContextRate{
				{Over: 200000, LLMPrice: model.LLMPrice{Input: 15}},
				{Over: 272000, LLMPrice: tier},
			})
			return p
		}()},
	} {
		if err := op.LLMCreate(row, ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := op.LLMDelete(row.Name, ctx); err != nil {
				t.Error(err)
			}
		})
	}
	const catalog = short + "-catalog"
	price.SetLLMPrice(catalog, withSchedule(true))
	t.Cleanup(func() { price.SetLLMPrice(catalog, model.LLMPrice{}) })
	for _, tc := range []struct {
		name, source string
		tier         bool
	}{
		{"  TEAM/MODAL-TIER-SHORT-FIXTURE  ", "team/" + short, true},
		{"manual/" + short, "manual/" + short, false},
		{"team/" + short + "-review", "team/" + short + "-review", false},
		{"team/" + catalog, "team/" + catalog, false},
		{"per-call/" + short, "per-call/" + short, false},
		{"team/" + short + "-conflict", "team/" + short + "-conflict", false},
	} {
		for mode := 0; mode < 3; mode++ { // measured, estimated prompt, only estimated output
			for _, split := range []bool{false, true} {
				var previous float64
				for _, n := range []int64{271999, 272000, 272001} {
					u := tm.Usage{PromptTokens: n, CompletionTokens: 5, SeparateCacheInputTokens: split,
						PromptTokensDetails: &tm.PromptTokensDetails{CachedTokens: 9}, CacheCreationInputTokens: 3}
					if split {
						u.PromptTokens -= 12
					}
					m := RelayMetrics{RequestModel: tc.name, usageEstimated: mode != 0,
						AccessPlan: &model.AccessPlan{BillingProfile: &model.AccessBillingProfile{
							DefaultMultiplier: 2, ModelRules: []model.AccessBillingModelRule{
								{ModelName: tc.source, Multiplier: 7, Enabled: false},
								{ModelName: tc.source, Multiplier: 1.25, Enabled: true},
							},
						}},
					}
					if mode == 2 {
						m.InternalResponse = &tm.InternalLLMResponse{Usage: &u}
					}
					s := m.buildBillingSnapshot(tc.name, &u)
					p := base
					if tc.tier && mode != 1 && n > 272000 {
						p = tier
					}
					if s.FinalMultiplier != 2.5 || s.BaseInputPrice != p.Input || s.BaseOutputPrice != p.Output ||
						s.BaseCacheReadPrice != p.CacheRead || s.BaseCacheWritePrice != p.CacheWrite {
						t.Fatalf("name=%s n=%d mode=%d split=%t snapshot=%+v", tc.name, n, mode, split, s)
					}
					units := (n-12)*int64(p.Input) + 9*int64(p.CacheRead) + 3*int64(p.CacheWrite) + 5*int64(p.Output)
					total := s.FinalInputCost + s.FinalCacheReadCost + s.FinalCacheWriteCost + s.FinalOutputCost
					checkModalAmount(t, int(n), tc.name, total, big.NewRat(units*5, 2_000_000))
					if total <= previous {
						t.Fatal("adding one ordinary input did not increase cost")
					}
					previous = total
				}
			}
		}
	}
}

// This is an arithmetic witness, not an approved maximum or charging policy.
func TestModalMultiplierProductAndDeliveryWitness(t *testing.T) {
	factor := math.Pow10(200)
	if math.IsInf(factor*10000, 0) || !math.IsInf(factor*factor, 1) {
		t.Fatal("expected finite individual factors and a non-finite product")
	}
	for _, success := range []bool{false, true} {
		for _, delivered := range []bool{false, true} {
			for _, cost := range []float64{0, 0.25} {
				if shouldBillUser(success, delivered, cost) != (success || (delivered && cost == 0.25)) {
					t.Fatalf("delivery gate success=%t delivered=%t cost=%g", success, delivered, cost)
				}
			}
		}
	}
}
