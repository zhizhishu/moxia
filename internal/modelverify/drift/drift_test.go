package drift

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/modelverify"
)

func TestSuiteAndAnswerKey(t *testing.T) {
	const golden = "17bb47fe4a088d4ef1e6104643b444ad6cf7a1b4874b0cf1a37988cb1a18cf54"
	if SuiteSHA256() != golden {
		t.Fatalf("suite or key changed; review versioning: %s", SuiteSHA256())
	}
	want := []string{"200", "119", "125", `"fir"`, "[4, 2]", `["y", "z"]`, "1", "[2,6,5]", `"elba"`, `["cedar","elm","fir","ash"]`, "[8,4]", "291"}
	qs := Suite()
	if len(qs) != len(want) {
		t.Fatal(len(qs))
	}
	counts := map[Category]int{}
	seen := map[string]bool{}
	for i, q := range qs {
		if seen[q.ID] || q.Prompt == "" || q.MaxTokens <= 0 {
			t.Fatal(q)
		}
		seen[q.ID] = true
		counts[q.Category]++
		if g := Grade(q.ID, " "+want[i]+"\n", false, "stop"); !g.Passed || g.Invalid || g.Extracted == "" {
			t.Fatalf("%s: %+v", q.ID, g)
		}
	}
	for _, c := range []Category{Arithmetic, JSONExtract, CodeTrace, Constraints} {
		if counts[c] != 3 {
			t.Fatalf("%s: %d", c, counts[c])
		}
	}
	qs[0].Prompt = "changed"
	if Suite()[0].Prompt == qs[0].Prompt || SuiteSHA256() != golden {
		t.Fatal("shared suite storage")
	}
}

func TestGradeRejectsUnusableContent(t *testing.T) {
	for _, tc := range []struct {
		id, answer, finish, reason string
		fromThinking               bool
	}{
		{"bad", "200", "stop", "unknown_question", false},
		{"a01", " ", "stop", "empty", false},
		{"a01", "200", "stop", "reasoning_fallback", true},
		{"a01", "200", "MAX_TOKENS", "truncated", false},
		{"a01", "200", "length", "truncated", false},
		{"a01", "200", "content_filter", "unusable_finish", false},
		{"a01", "200 and 1", "", "invalid_format", false},
		{"a01", "2e2", "", "invalid_format", false},
		{"a01", "200 200", "", "invalid_format", false},
		{"a01", strings.Repeat("9", 4097), "", "invalid_format", false},
		{"j02", "[4,true]", "", "invalid_format", false},
		{"j01", "null", "", "invalid_format", false},
	} {
		g := Grade(tc.id, tc.answer, tc.fromThinking, tc.finish)
		if !g.Invalid || g.Passed || g.Reason != tc.reason || g.Extracted != "" {
			t.Fatalf("%s: %+v", tc.id, g)
		}
	}
	for _, tc := range []struct{ id, answer string }{{"j02", "[2,4]"}, {"j02", "[]"}, {"a01", "201"}} {
		g := Grade(tc.id, tc.answer, false, "stop")
		if g.Passed || g.Invalid || g.Reason != "wrong_answer" {
			t.Fatal(g)
		}
	}
}

func near(t *testing.T, a, b float64) {
	t.Helper()
	if !finite(a) || math.Abs(a-b) > 1e-9 {
		t.Fatalf("got %g want %g", a, b)
	}
}

func metrics() LogprobMetrics {
	return SummarizeLogprobs([]modelverify.TokenLogprob{{Token: "B", Logprob: math.Log(.25), Top: []modelverify.TopLogprobAlt{
		{Token: "B", Logprob: math.Log(.25)}, {Token: "A", Logprob: math.Log(.5)},
	}}}, "captured")
}

func TestTopKResidualAndUnavailable(t *testing.T) {
	m := metrics()
	if !captured(&m) || m.CapturedTokens != 1 {
		t.Fatal(m)
	}
	near(t, *m.MeanTop1Prob, .5)
	near(t, *m.MeanCoarseEntropy, 1.5)
	// A real certainty-like reading is distinguishable from a missing reading.
	z := SummarizeLogprobs([]modelverify.TokenLogprob{{Token: "A", Top: []modelverify.TopLogprobAlt{{Token: "A"}}}}, "captured")
	if !captured(&z) || *z.MeanCoarseEntropy != 0 {
		t.Fatal(z)
	}
	for _, status := range []string{"", "not_returned", "unsupported_protocol", "unsupported_upstream", "invalid", "captured", "unrecognized"} {
		u := SummarizeLogprobs(nil, status)
		b, err := json.Marshal(u)
		if err != nil || u.Status == "captured" || u.MeanCoarseEntropy != nil || u.MeanTop1Prob != nil || strings.Contains(string(b), "mean_") {
			t.Fatalf("%s: %+v", status, u)
		}
	}
	for _, top := range [][]modelverify.TopLogprobAlt{
		nil,
		{{Token: "A", Logprob: math.NaN()}},
		{{Token: "A", Logprob: math.Inf(-1)}},
		{{Token: "A", Logprob: 0.1}},
		{{Token: "A", Logprob: -9999}},
		{{Token: "A"}, {Token: "B"}},
		{{Token: "A", Logprob: -1}, {Token: "A", Logprob: -1}},
	} {
		u := SummarizeLogprobs([]modelverify.TokenLogprob{{Token: "A", Top: top}}, "captured")
		if u.Status != "invalid" || u.CapturedTokens != 0 || u.MeanCoarseEntropy != nil {
			t.Fatal(u)
		}
	}
}

func fixture(repeats int) []ItemRecord {
	var out []ItemRecord
	for repeat := 1; repeat <= repeats; repeat++ {
		for _, q := range Suite() {
			out = append(out, ItemRecord{QuestionID: q.ID, Repeat: repeat, Category: q.Category, Passed: true})
		}
	}
	return out
}

func TestSummaryKeepsEveryRow(t *testing.T) {
	rows := fixture(1)
	rows[0].Invalid, rows[1].Failed, rows[2].Truncated = true, true, true
	rows[3].Passed = false
	m := metrics()
	rows[4].Logprobs = &m
	g := SummarizeRun(rows, true)
	if g.Total != 12 || g.Passed != 8 || g.Invalid != 1 || g.Failed != 1 || g.Truncated != 1 ||
		g.Categories[0].Total != 3 || g.Categories[0].Passed != 0 || g.LogprobsCapturedItems != 1 || g.LogprobsStatus != "partial" {
		t.Fatal(g)
	}
	near(t, g.PassRate, 8.0/12)
	near(t, *g.MeanCoarseEntropy, 1.5)
	if !(0 < g.CI95Low && g.CI95Low < g.PassRate && g.PassRate < g.CI95High && g.CI95High < 1) {
		t.Fatal(g)
	}
	off := SummarizeRun(rows, false)
	if off.MeanTop1Prob != nil || off.LogprobsStatus != "off" {
		t.Fatal(off)
	}
	empty := SummarizeRun(nil, true)
	if empty.Total != 0 || empty.MeanCoarseEntropy != nil || empty.LogprobsStatus != "not_returned" {
		t.Fatal(empty)
	}
	if lo, _ := wilson(0, 12); lo != 0 {
		t.Fatal(lo)
	}
	if _, hi := wilson(12, 12); hi != 1 {
		t.Fatal(hi)
	}
}

func compare(a, b []ItemRecord) CompareReport {
	h := SuiteSHA256()
	return CompareRuns(SuiteID, h, a, SuiteID, h, b)
}

func TestCompareOfflinePairedAndOrderIndependent(t *testing.T) {
	a, b := fixture(2), fixture(2)
	for i := 0; i < 6; i++ {
		a[i].Failed, a[i].Reason = true, "transport"
	}
	m := metrics()
	a[8].Logprobs, b[9].Logprobs = &m, &m // unpaired coverage
	for i, j := 0, len(a)-1; i < j; i, j = i+1, j-1 {
		a[i], a[j] = a[j], a[i]
	}
	r := compare(a, b)
	if !r.Compatible || r.PairedCount != 24 || len(r.Pairs) != 24 || r.Regressed != 6 || r.Improved != 0 || r.Verdict != "regressed" ||
		r.Pairs[0].CandidateReason != "transport" || r.EntropyDelta != nil || r.Top1ProbDelta != nil {
		t.Fatal(r)
	}
	near(t, r.DeltaPassRate, -.25)
	near(t, *r.McNemarP, .03125)
}

func TestCompareRefusesUnbalancedOrCorruptSets(t *testing.T) {
	for _, mutate := range []func([]ItemRecord){
		func(a []ItemRecord) { a[0] = a[1] },
		func(a []ItemRecord) { a[0].QuestionID = "unknown" },
		func(a []ItemRecord) { a[0].Category = Constraints },
		func(a []ItemRecord) { a[0].Repeat = 0 },
	} {
		a, b := fixture(1), fixture(1)
		mutate(a)
		if r := compare(a, b); r.Compatible || r.McNemarP != nil || r.PairedCount != 0 {
			t.Fatal(r)
		}
	}
	a, b := fixture(1), fixture(2)
	h := SuiteSHA256()
	for _, r := range []CompareReport{
		compare(a, b), compare(a[:11], a[:11]), compare(nil, nil),
		CompareRuns(SuiteID, "wrong", a, SuiteID, h, a), CompareRuns("other", h, a, SuiteID, h, a),
	} {
		if r.Compatible || r.IncompatibilityReason == "" || r.Verdict != "incompatible" || r.Disclaimer == "" {
			t.Fatal(r)
		}
	}
}

func TestCompareMatchedMetricsAndMixedVerdict(t *testing.T) {
	a, b := fixture(1), fixture(1)
	a[0].Passed, b[1].Passed = false, false
	m, n := metrics(), metrics()
	top, bits := .75, .8
	n.MeanTop1Prob, n.MeanCoarseEntropy = &top, &bits
	a[4].Logprobs, b[4].Logprobs = &n, &m
	r := compare(a, b)
	if r.Verdict != "mixed" || r.Regressed != 1 || r.Improved != 1 {
		t.Fatal(r)
	}
	near(t, *r.EntropyDelta, -.7)
	near(t, *r.Top1ProbDelta, .25)
	near(t, *r.McNemarP, 1)
	if same := compare(a, a); same.Verdict != "no_change" || *same.McNemarP != 1 {
		t.Fatal(same)
	}
}
