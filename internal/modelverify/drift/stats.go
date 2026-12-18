package drift

import (
	"math"

	"github.com/zhizhishu/moxia/internal/modelverify"
)

type LogprobMetrics struct {
	Status            string   `json:"status"`
	CapturedTokens    int      `json:"captured_tokens"`
	MeanTop1Prob      *float64 `json:"mean_top1_prob,omitempty"`
	MeanCoarseEntropy *float64 `json:"mean_coarse_entropy,omitempty"`
}

type ItemRecord struct {
	QuestionID   string          `json:"question_id"`
	Category     Category        `json:"category"`
	Repeat       int             `json:"repeat"`
	Passed       bool            `json:"passed"`
	Invalid      bool            `json:"invalid"`
	Failed       bool            `json:"failed"`
	Truncated    bool            `json:"truncated"`
	Reason       string          `json:"reason,omitempty"`
	Excerpt      string          `json:"excerpt,omitempty"`
	LatencyMS    int64           `json:"latency_ms"`
	FinishReason string          `json:"finish_reason,omitempty"`
	Logprobs     *LogprobMetrics `json:"logprobs,omitempty"`
}

type CategoryStat struct {
	Category Category `json:"category"`
	Passed   int      `json:"passed"`
	Total    int      `json:"total"`
	PassRate float64  `json:"pass_rate"`
}

type RunSummary struct {
	Total                 int            `json:"total"`
	Passed                int            `json:"passed"`
	Failed                int            `json:"failed"`
	Invalid               int            `json:"invalid"`
	Truncated             int            `json:"truncated"`
	PassRate              float64        `json:"pass_rate"`
	CI95Low               float64        `json:"ci95_low"`
	CI95High              float64        `json:"ci95_high"`
	Categories            []CategoryStat `json:"categories"`
	LogprobsCapturedItems int            `json:"logprobs_captured_items"`
	LogprobsStatus        string         `json:"logprobs_status"`
	MeanTop1Prob          *float64       `json:"mean_top1_prob,omitempty"`
	MeanCoarseEntropy     *float64       `json:"mean_coarse_entropy,omitempty"`
}

type PairDiff struct {
	QuestionID      string   `json:"question_id"`
	Category        Category `json:"category"`
	BaselinePassed  bool     `json:"baseline_passed"`
	CandidatePassed bool     `json:"candidate_passed"`
	BaselineReason  string   `json:"baseline_reason,omitempty"`
	CandidateReason string   `json:"candidate_reason,omitempty"`
}

type CompareReport struct {
	Compatible            bool       `json:"compatible"`
	IncompatibilityReason string     `json:"incompatibility_reason,omitempty"`
	Verdict               string     `json:"verdict"`
	Headline              string     `json:"headline"`
	Disclaimer            string     `json:"disclaimer"`
	PairedCount           int        `json:"paired_count"`
	CandidatePassRate     float64    `json:"candidate_pass_rate"`
	BaselinePassRate      float64    `json:"baseline_pass_rate"`
	DeltaPassRate         float64    `json:"delta_pass_rate"`
	Regressed             int        `json:"regressed"`
	Improved              int        `json:"improved"`
	McNemarP              *float64   `json:"mcnemar_p,omitempty"`
	EntropyDelta          *float64   `json:"entropy_delta,omitempty"`
	Top1ProbDelta         *float64   `json:"top1_prob_delta,omitempty"`
	Pairs                 []PairDiff `json:"pairs"`
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func info(p float64) float64 {
	if p == 0 {
		return 0
	}
	return -p * math.Log2(p)
}

// Coarse entropy (bits) uses the reported top-k bins plus a single residual
// bin. This is neither vocabulary entropy nor a renormalization over top-k.
func SummarizeLogprobs(tokens []modelverify.TokenLogprob, status string) LogprobMetrics {
	switch status {
	case "", "not_returned":
		return LogprobMetrics{Status: "not_returned"}
	case "unsupported_protocol", "unsupported_upstream", "invalid":
		return LogprobMetrics{Status: status}
	case "captured":
	default:
		return LogprobMetrics{Status: "invalid"}
	}
	bad := LogprobMetrics{Status: "invalid"}
	if len(tokens) == 0 {
		return bad
	}
	var peak, entropy float64
	for _, t := range tokens {
		if len(t.Top) < 1 || len(t.Top) > 5 || t.Token == "" || !finite(t.Logprob) || t.Logprob > 0 {
			return bad
		}
		seen := make(map[string]bool, len(t.Top))
		var mass, high, bits float64
		for _, a := range t.Top {
			if a.Token == "" || seen[a.Token] || !finite(a.Logprob) || a.Logprob > 0 || a.Logprob <= -9999 {
				return bad
			}
			seen[a.Token] = true
			p := math.Exp(a.Logprob)
			mass += p
			high = math.Max(high, p)
			bits += info(p)
		}
		if mass > 1.000001 || high == 0 {
			return bad
		}
		peak += high
		entropy += bits + info(math.Max(0, 1-mass))
	}
	n := float64(len(tokens))
	peak, entropy = peak/n, entropy/n
	return LogprobMetrics{Status: "captured", CapturedTokens: len(tokens), MeanTop1Prob: &peak, MeanCoarseEntropy: &entropy}
}

func captured(m *LogprobMetrics) bool {
	return m != nil && m.Status == "captured" && m.CapturedTokens > 0 &&
		m.MeanTop1Prob != nil && finite(*m.MeanTop1Prob) && *m.MeanTop1Prob >= 0 && *m.MeanTop1Prob <= 1 &&
		m.MeanCoarseEntropy != nil && finite(*m.MeanCoarseEntropy) && *m.MeanCoarseEntropy >= 0
}

func passed(item ItemRecord) bool {
	return item.Passed && !item.Invalid && !item.Failed && !item.Truncated
}

// Wilson score interval for the observed success fraction (unadjusted, two-sided).
func wilson(k, n int) (float64, float64) {
	if n == 0 {
		return 0, 0
	}
	const z = 1.959963984540054
	total, p := float64(n), float64(k)/float64(n)
	d := 1 + z*z/total
	center := (p + z*z/(2*total)) / d
	margin := z * math.Sqrt((p*(1-p)+z*z/(4*total))/total) / d
	lo, hi := math.Max(0, center-margin), math.Min(1, center+margin)
	if k == 0 {
		lo = 0
	}
	if k == n {
		hi = 1
	}
	return lo, hi
}

// Score every row; invalid, truncated and transport failures cannot pass.
// Summary logprobs are item-weighted, so long answers do not dominate.
func SummarizeRun(items []ItemRecord, wantLogprobs bool) RunSummary {
	s := RunSummary{Total: len(items), LogprobsStatus: "off"}
	for _, c := range []Category{Arithmetic, JSONExtract, CodeTrace, Constraints} {
		s.Categories = append(s.Categories, CategoryStat{Category: c})
	}
	var peak, entropy float64
	statuses := map[string]int{}
	for _, it := range items {
		ok := passed(it)
		if ok {
			s.Passed++
		}
		if it.Invalid {
			s.Invalid++
		}
		if it.Failed {
			s.Failed++
		}
		if it.Truncated {
			s.Truncated++
		}
		for i := range s.Categories {
			c := &s.Categories[i]
			if c.Category == it.Category {
				c.Total++
				if ok {
					c.Passed++
				}
			}
		}
		if !wantLogprobs {
			continue
		}
		m := it.Logprobs
		switch {
		case captured(m):
			s.LogprobsCapturedItems++
			peak += *m.MeanTop1Prob
			entropy += *m.MeanCoarseEntropy
		case m == nil || m.Status == "" || m.Status == "not_returned":
			statuses["not_returned"]++
		case m.Status == "unsupported_upstream" || m.Status == "unsupported_protocol":
			statuses[m.Status]++
		default:
			statuses["invalid"]++
		}
	}
	for i := range s.Categories {
		c := &s.Categories[i]
		if c.Total > 0 {
			c.PassRate = float64(c.Passed) / float64(c.Total)
		}
	}
	if s.Total != 0 {
		s.PassRate = float64(s.Passed) / float64(s.Total)
	}
	s.CI95Low, s.CI95High = wilson(s.Passed, s.Total)
	if !wantLogprobs {
		return s
	}
	if n := s.LogprobsCapturedItems; n > 0 {
		s.LogprobsStatus = "captured"
		if n < s.Total {
			s.LogprobsStatus = "partial"
		}
		peak, entropy = peak/float64(n), entropy/float64(n)
		s.MeanTop1Prob, s.MeanCoarseEntropy = &peak, &entropy
	} else {
		s.LogprobsStatus = "not_returned"
		for _, status := range []string{"invalid", "unsupported_protocol", "unsupported_upstream"} {
			if statuses[status] > 0 {
				s.LogprobsStatus = status
				break
			}
		}
	}
	return s
}

type pairKey struct {
	id  string
	rep int
}

func indexRows(rows []ItemRecord) (map[pairKey]ItemRecord, bool) {
	repeats := len(rows) / len(fixed)
	if (repeats != 1 && repeats != 2) || len(rows) != repeats*len(fixed) {
		return nil, false
	}
	cat := map[string]Category{}
	for _, q := range fixed {
		cat[q.ID] = q.Category
	}
	index := make(map[pairKey]ItemRecord, len(rows))
	for _, it := range rows {
		k := pairKey{it.QuestionID, it.Repeat}
		c, known := cat[k.id]
		_, dup := index[k]
		if !known || dup || k.rep < 1 || k.rep > repeats || it.Category != c {
			return nil, false
		}
		index[k] = it
	}
	return index, true
}

// Exact two-sided McNemar: 2*P(Binomial(b+c, 1/2) <= min(b,c)).
// There are at most 24 discordant pairs, so exact binomial coefficients fit.
func mcnemar(b, c int) float64 {
	n := b + c
	if b > c {
		b = c
	}
	term, sum := 1, 1
	for i := 1; i <= b; i++ {
		term = term * (n - i + 1) / i
		sum += term
	}
	return math.Min(1, math.Ldexp(float64(sum), 1-n))
}

func CompareRuns(candidateSuite, candidateHash string, candidateItems []ItemRecord, baselineSuite, baselineHash string, baselineItems []ItemRecord) CompareReport {
	r := CompareReport{Verdict: "incompatible", Headline: "记录无法逐项配对", Disclaimer: Disclaimer, Pairs: []PairDiff{}}
	if candidateSuite != SuiteID || candidateSuite != baselineSuite || candidateHash != baselineHash || candidateHash != SuiteSHA256() {
		r.IncompatibilityReason = "suite_or_hash_mismatch"
		return r
	}
	a, okA := indexRows(candidateItems)
	b, okB := indexRows(baselineItems)
	if !okA || !okB || len(a) != len(b) {
		r.IncompatibilityReason = "incomplete_or_mismatched_pairs"
		return r
	}
	var aPass, bPass, pairedMetrics int
	var entropyDelta, top1Delta float64
	for rep := 1; rep <= len(a)/len(fixed); rep++ {
		for _, q := range fixed {
			k := pairKey{q.ID, rep}
			ai, bi := a[k], b[k]
			ap, bp := passed(ai), passed(bi)
			if ap {
				aPass++
			}
			if bp {
				bPass++
			}
			if ap && !bp {
				r.Improved++
			}
			if bp && !ap {
				r.Regressed++
			}
			r.Pairs = append(r.Pairs, PairDiff{QuestionID: q.ID, Category: q.Category, CandidatePassed: ap,
				BaselinePassed: bp, CandidateReason: ai.Reason, BaselineReason: bi.Reason})
			if captured(ai.Logprobs) && captured(bi.Logprobs) {
				pairedMetrics++
				entropyDelta += *ai.Logprobs.MeanCoarseEntropy - *bi.Logprobs.MeanCoarseEntropy
				top1Delta += *ai.Logprobs.MeanTop1Prob - *bi.Logprobs.MeanTop1Prob
			}
		}
	}
	r.Compatible, r.PairedCount = true, len(a)
	r.CandidatePassRate, r.BaselinePassRate = float64(aPass)/float64(len(a)), float64(bPass)/float64(len(a))
	r.DeltaPassRate = float64(aPass-bPass) / float64(len(a))
	p := mcnemar(r.Improved, r.Regressed)
	r.McNemarP = &p
	if pairedMetrics > 0 {
		entropyDelta /= float64(pairedMetrics)
		top1Delta /= float64(pairedMetrics)
		r.EntropyDelta, r.Top1ProbDelta = &entropyDelta, &top1Delta
	}
	switch {
	case r.Improved > r.Regressed:
		r.Verdict, r.Headline = "improved", "候选在本题集的通过率较高"
	case r.Regressed > r.Improved:
		r.Verdict, r.Headline = "regressed", "候选在本题集的通过率较低"
	case r.Regressed > 0:
		r.Verdict, r.Headline = "mixed", "通过率相同，但通过的题目有变化"
	default:
		r.Verdict, r.Headline = "no_change", "本题集逐项通过情况相同"
	}
	return r
}
