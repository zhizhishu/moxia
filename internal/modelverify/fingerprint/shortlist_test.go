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
	copy := *d
	h := *d.Calibration
	copy.Calibration = &h
	h.RerankTau = 0
	if probs := Calibrate(make([]float64, len(copy.ModelIDs)), &copy); probs != nil {
		t.Fatal("bad rerank tau produced probabilities")
	}
}

func TestScoreModes(t *testing.T) {
	texts, counts := goldenTexts(t)
	var samples []Output
	for i, s := range texts {
		samples = append(samples, Output{Text: s, ExpectedCount: counts[i]})
	}
	for i := 1; i <= 3; i++ {
		a, err := Analyze(samples[:i])
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && (a.ScoreMode != "first_pass" || a.Probability != nil) {
			t.Fatalf("partial group was calibrated: %s", a.ScoreMode)
		}
		if i == 3 && adjustShortlist == nil && (a.ScoreMode != "first_pass_only" || a.Decision != DecisionPartial || a.Probability != nil) {
			t.Fatal("missing kernel must not report complete calibrated result")
		}
		if i == 3 && adjustShortlist != nil && (a.ScoreMode != "shortlist_0.3" || a.Decision != DecisionScorable || a.Probability == nil) {
			t.Fatal("complete group did not use SDK 0.3 kernel")
		}
	}
}

func TestCanceledShortlistCannotProduceCalibratedResult(t *testing.T) {
	if adjustShortlist == nil {
		t.Skip("WASM build only")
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
