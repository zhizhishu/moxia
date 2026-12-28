package fingerprint

import (
	"context"
	"math"
	"testing"
)

func TestPackedGroupsRejectBadLengthsAndValues(t *testing.T) {
	for _, row := range [][]float64{nil, {1}, {1, 2, 3}, {0, 1}, {1, 1, 42, 1, 8, 1, math.NaN()}, {1, 1, 42, 1, 8, 1, 356}, {1, 1.5, 42, 1, 8, 1, 1}} {
		if validReferenceGroups(row) {
			t.Fatalf("accepted damaged reference %v", row)
		}
	}
	if !validReferenceGroups([]float64{1, 1, 42, 2, 8, 355, 1, 17}) {
		t.Fatal("rejected valid packed triple")
	}
}

func TestCalibrateRejectsBadShortlistTemperature(t *testing.T) {
	d, err := LoadDetector()
	if err != nil {
		t.Fatal(err)
	}
	zeros := make([]float64, len(d.ModelIDs))
	clone := func(version int, mutate func(*Calibration)) *Detector {
		copy := *d
		h := *d.Calibration
		copy.Calibration = &h
		copy.RerankVersion = version
		if mutate != nil {
			mutate(&h)
		}
		return &copy
	}
	// v1（显式 1）与旧数据缺省版本（0）都走 rerank_tau。
	for _, version := range []int{0, 1} {
		if probs := Calibrate(zeros, clone(version, func(h *Calibration) { h.RerankTau = 0 })); probs != nil {
			t.Fatalf("bad rerank tau (version %d) produced probabilities", version)
		}
	}
	// v2 缺 transition_tau 时绝不退回 rerank_tau。
	if probs := Calibrate(zeros, clone(2, func(h *Calibration) { h.TransitionTau = 0 })); probs != nil {
		t.Fatal("v2 without transition tau fell back to rerank tau")
	}
	// v2 有有效 transition_tau 时只用它，即使 rerank_tau 为 0。
	probs := Calibrate(zeros, clone(2, func(h *Calibration) { h.RerankTau = 0; h.TransitionTau = 4.5 }))
	if probs == nil || len(probs) != len(d.ModelIDs) {
		t.Fatal("valid v2 transition tau did not calibrate")
	}
	sum := 0.0
	for _, p := range probs {
		sum += p
	}
	requireClose(t, "v2 calibration sum", sum, 1)
}

func TestRankingTemperatureSelectsByVersion(t *testing.T) {
	cal := &Calibration{Schema: "shared-confidence-v2", Method: "ranking-temperature", Tau: 6, RerankTau: 4, TransitionTau: 3}
	for _, tc := range []struct {
		name string
		det  Detector
		want float64
		ok   bool
	}{
		{"no shortlist uses tau", Detector{Calibration: cal}, 6, true},
		{"default version uses rerank_tau", Detector{Calibration: cal, Rerank: [][]float64{{1}}}, 4, true},
		{"explicit v1 uses rerank_tau", Detector{Calibration: cal, Rerank: [][]float64{{1}}, RerankVersion: 1}, 4, true},
		{"v2 uses transition_tau", Detector{Calibration: cal, Rerank: [][]float64{{1}}, RerankVersion: 2}, 3, true},
		{"v2 without transition_tau is unavailable", Detector{Calibration: &Calibration{Tau: 6, RerankTau: 4}, Rerank: [][]float64{{1}}, RerankVersion: 2}, 0, false},
		{"nil calibration", Detector{}, 0, false},
	} {
		got, ok := tc.det.rankingTemperature()
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("%s: got (%v,%v) want (%v,%v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestScoreModes(t *testing.T) {
	texts, counts := goldenTexts(t)
	var samples []Output
	for i, s := range texts {
		samples = append(samples, Output{Text: s, ExpectedCount: counts[i]})
	}
	det, err := LoadDetector()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		a, err := Analyze(samples[:i])
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && (a.ScoreMode != ScoreModeFirstPass || a.Probability != nil) {
			t.Fatalf("partial group was calibrated: %s", a.ScoreMode)
		}
		if i == 3 && adjustShortlist == nil && (a.ScoreMode != ScoreModeFirstPassOnly || a.Decision != DecisionPartial || a.Probability != nil) {
			t.Fatal("missing kernel must not report complete calibrated result")
		}
		if i == 3 && adjustShortlist != nil {
			if a.ScoreMode != ScoreModeShortlist || a.Decision != DecisionScorable || a.Probability == nil {
				t.Fatalf("complete group did not use native shortlist kernel: mode=%s decision=%s", a.ScoreMode, a.Decision)
			}
			if a.RerankVersion != det.rerankVersion() {
				t.Fatalf("rerank version = %d, want %d", a.RerankVersion, det.rerankVersion())
			}
			wantTau, ok := det.rankingTemperature()
			if !ok || a.CalibrationTau != wantTau {
				t.Fatalf("calibration tau = %v, want %v", a.CalibrationTau, wantTau)
			}
		}
	}
}

func TestNoKernelFallsBackToFirstPassOnly(t *testing.T) {
	saved := adjustShortlist
	adjustShortlist = nil
	defer func() { adjustShortlist = saved }()
	texts, counts := goldenTexts(t)
	var samples []Output
	for i, s := range texts {
		samples = append(samples, Output{Text: s, ExpectedCount: counts[i]})
	}
	a, err := Analyze(samples)
	if err != nil {
		t.Fatal(err)
	}
	if a.ScoreMode != ScoreModeFirstPassOnly || a.Decision != DecisionPartial || a.Probability != nil || a.CalibrationTau != 0 {
		t.Fatalf("no-kernel path did not degrade to first-pass only: mode=%s decision=%s prob=%v tau=%v", a.ScoreMode, a.Decision, a.Probability, a.CalibrationTau)
	}
	if len(a.Results) == 0 {
		t.Fatal("no-kernel path should still rank candidates")
	}
}

func TestCanceledShortlistCannotProduceCalibratedResult(t *testing.T) {
	if adjustShortlist == nil {
		t.Skip("shortlist kernel build only")
	}
	texts, counts := goldenTexts(t)
	var samples []Output
	for i, s := range texts {
		samples = append(samples, Output{Text: s, ExpectedCount: counts[i]})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if a, err := AnalyzeContext(ctx, samples); err == nil || a != nil {
		t.Fatal("kernel cancellation must not produce a ranking")
	}
}
