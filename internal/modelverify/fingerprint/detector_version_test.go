package fingerprint

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

// syntheticDetector 构造一份最小 shared-detector-v2 制品，专门验证版本、schema 与校准温度选择，
// 不依赖内置的大数据文件（旧 83 模型与新 90 模型制品都能通过同一套版本规则解码）。
func syntheticDetector(t *testing.T, header map[string]any, floats []float32) []byte {
	t.Helper()
	raw, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	start := ((4 + len(raw)) + 3) / 4 * 4
	out := make([]byte, start+len(floats)*4)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(raw)))
	copy(out[4:], raw)
	n := len(floats)
	for i, v := range floats {
		bits := math.Float32bits(v)
		out[start+i] = byte(bits)
		out[start+n+i] = byte(bits >> 8)
		out[start+2*n+i] = byte(bits >> 16)
		out[start+3*n+i] = byte(bits >> 24)
	}
	return out
}

func syntheticHeader(version *int, transitionTau *float64, withRerank bool) map[string]any {
	calibration := map[string]any{
		"schema":          "shared-confidence-v2",
		"method":          "ranking-temperature",
		"tau":             6.0,
		"rerank_tau":      4.0,
		"calibration_run": "synthetic",
		"binding": map[string]any{
			"base_sha256":      "base-sha",
			"reference_sha256": "ref-sha",
			"model_ids":        []string{"m1", "m2"},
		},
	}
	if transitionTau != nil {
		calibration["transition_tau"] = *transitionTau
	}
	header := map[string]any{
		"schema":                  "shared-detector-v2",
		"base_sha256":             "base-sha",
		"source_reference_sha256": "ref-sha",
		"bank_built_at":           "2026-12-27T08:59:18.383Z",
		"model_ids":               []string{"m1", "m2"},
		"response_counts":         []int{1, 1},
		"calibration":             calibration,
		"ranker":                  map[string]any{},
	}
	if version != nil {
		header["rerank_version"] = *version
	}
	if withRerank {
		header["rerank"] = []map[string]any{
			{"$f32": 0, "n": 13},
			{"$f32": 13, "n": 13},
		}
	}
	return header
}

func syntheticPackedRow() []float32 {
	return []float32{1, 3, 1, 2, 3, 3, 4, 5, 6, 3, 7, 8, 9}
}

func TestDecodeDetectorVersionAndTransitionTau(t *testing.T) {
	one, two := 1, 2
	three := 3
	tau3 := 3.0
	row := syntheticPackedRow()
	floats := append(append([]float32{}, row...), row...)
	for _, tc := range []struct {
		name       string
		version    *int
		transition *float64
		wantErr    bool
		wantVer    int
		wantTau    float64
		wantTauOK  bool
	}{
		{"old data without rerank_version uses v1 and rerank_tau", nil, nil, false, 1, 4.0, true},
		{"explicit rerank_version 1 uses rerank_tau", &one, nil, false, 1, 4.0, true},
		{"rerank_version 2 uses transition_tau", &two, &tau3, false, 2, 3.0, true},
		{"rerank_version 2 without transition_tau is uncalibrated", &two, nil, false, 2, 0, false},
		{"unknown rerank_version is rejected", &three, &tau3, true, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			det, err := DecodeDetector(syntheticDetector(t, syntheticHeader(tc.version, tc.transition, true), floats))
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected decode error")
				}
				return
			}
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := det.rerankVersion(); got != tc.wantVer {
				t.Fatalf("rerankVersion = %d, want %d", got, tc.wantVer)
			}
			tau, ok := det.rankingTemperature()
			if ok != tc.wantTauOK || (ok && tau != tc.wantTau) {
				t.Fatalf("rankingTemperature = (%v,%v), want (%v,%v)", tau, ok, tc.wantTau, tc.wantTauOK)
			}
			probs := Calibrate(make([]float64, len(det.ModelIDs)), det)
			if tc.wantTauOK {
				if probs == nil || len(probs) != len(det.ModelIDs) {
					t.Fatal("calibration failed for a valid synthetic detector")
				}
				sum := 0.0
				for _, p := range probs {
					sum += p
				}
				requireClose(t, "synthetic calibration sum", sum, 1)
			} else if probs != nil {
				t.Fatal("uncalibrated synthetic detector produced probabilities")
			}
		})
	}
}

func TestDecodeDetectorRejectsVersionedHeaderWithoutRerank(t *testing.T) {
	two := 2
	if _, err := DecodeDetector(syntheticDetector(t, syntheticHeader(&two, nil, false), []float32{1})); err == nil {
		t.Fatal("versioned detector without rerank data must be rejected")
	}
}

func TestDecodeDetectorRejectsUnsupportedSchema(t *testing.T) {
	header := syntheticHeader(nil, nil, true)
	header["schema"] = "shared-detector-v3"
	row := syntheticPackedRow()
	if _, err := DecodeDetector(syntheticDetector(t, header, append(append([]float32{}, row...), row...))); err == nil {
		t.Fatal("unsupported detector schema must be rejected")
	}
}
