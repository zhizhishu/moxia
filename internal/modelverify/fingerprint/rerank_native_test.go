package fingerprint

import (
	"context"
	"errors"
	"math"
	"testing"
)

// 原生 Go 0.4 短名单核的单元测试：不依赖大数据文件，直接验证 v1/v2 两条路径、
// 参考组解码边界与取消语义，确保旧数据（缺省 rerank_version）与 v2 transition 都能跑通。
func pseudoNumbers(seed, n int) []int {
	out := make([]int, n)
	x := uint32(seed)*2654435761 + 12345
	for i := range out {
		x = x*1664525 + 1013904223
		out[i] = int(x%355) + 1
	}
	return out
}

func packModel(groups, answerLen, seed int) []float64 {
	words := []float64{float64(groups)}
	for g := 0; g < groups; g++ {
		for a := 0; a < 3; a++ {
			nums := pseudoNumbers(seed+g*3+a, answerLen)
			words = append(words, float64(len(nums)))
			for _, v := range nums {
				words = append(words, float64(v))
			}
		}
	}
	return words
}

func syntheticShortlistFixture() (packed [][]float64, query [][]int) {
	packed = [][]float64{packModel(2, 80, 11), packModel(2, 80, 97)}
	for a := 0; a < 3; a++ {
		query = append(query, pseudoNumbers(211+a, 80))
	}
	return packed, query
}

func TestNativeShortlistVersionBlocks(t *testing.T) {
	packed, query := syntheticShortlistFixture()
	for _, tc := range []struct {
		name        string
		transitions bool
		blocks      int
	}{
		{"v1 old detector path", false, 17},
		{"v2 transition path", true, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scores := []float64{1.0, 0.5}
			kernel := newNativeShortlist(packed, tc.transitions)
			if err := kernel.adjust(context.Background(), scores, query); err != nil {
				t.Fatalf("adjust: %v", err)
			}
			fit := kernel.last.Load()
			if fit == nil {
				t.Fatal("fit was not retained")
			}
			if len(fit.blocks) != tc.blocks {
				t.Fatalf("fit blocks = %d, want %d", len(fit.blocks), tc.blocks)
			}
			if len(fit.ids) != 2 || fit.ids[0] != 0 || fit.ids[1] != 1 {
				t.Fatalf("fit ids = %v", fit.ids)
			}
			for i, score := range scores {
				if math.IsNaN(score) || math.IsInf(score, 0) {
					t.Fatalf("score %d is not finite: %v", i, score)
				}
			}
		})
	}
}

func TestNativeShortlistRejectsBadReferenceGroups(t *testing.T) {
	row := packModel(1, 80, 5)
	if _, err := unpackGroups(row, false); err != nil {
		t.Fatalf("valid packed group rejected: %v", err)
	}
	short := append([]float64(nil), row...)
	short[1] = 79
	badValue := append([]float64(nil), row...)
	badValue[2] = 356
	trailing := append(append([]float64(nil), row...), 1)
	for name, words := range map[string][]float64{"short answer": short, "out of range": badValue, "trailing words": trailing} {
		if _, err := unpackGroups(words, false); !errors.Is(err, errShortlist) {
			t.Fatalf("%s: expected errShortlist, got %v", name, err)
		}
	}
	packed := [][]float64{short, row}
	kernel := newNativeShortlist(packed, false)
	if err := kernel.adjust(context.Background(), []float64{1, 0.5}, [][]int{pseudoNumbers(1, 80), pseudoNumbers(2, 80), pseudoNumbers(3, 80)}); !errors.Is(err, errShortlist) {
		t.Fatalf("adjust with damaged reference: got %v", err)
	}
}

func TestNativeShortlistShortAnswersAreLeftAlone(t *testing.T) {
	packed, query := syntheticShortlistFixture()
	kernel := newNativeShortlist(packed, true)
	query[0] = query[0][:79]
	scores := []float64{1.0, 0.5}
	if err := kernel.adjust(context.Background(), scores, query); err != nil {
		t.Fatalf("short answer should be ignored, got %v", err)
	}
	if scores[0] != 1.0 || scores[1] != 0.5 {
		t.Fatalf("short answer changed scores: %v", scores)
	}
	if kernel.last.Load() != nil {
		t.Fatal("short answer should not trigger a fit")
	}
}

func TestNativeShortlistHonorsContextCancellation(t *testing.T) {
	packed, query := syntheticShortlistFixture()
	kernel := newNativeShortlist(packed, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scores := []float64{1.0, 0.5}
	if err := kernel.adjust(ctx, scores, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if scores[0] != 1.0 || scores[1] != 0.5 {
		t.Fatalf("cancelled adjust changed scores: %v", scores)
	}
	if kernel.last.Load() != nil {
		t.Fatal("cancelled adjust should not cache a fit")
	}
}

func TestNativeAdjustShortlistUsesDetectorVersion(t *testing.T) {
	packed, query := syntheticShortlistFixture()
	for _, tc := range []struct {
		version int
		blocks  int
	}{
		{0, 17},
		{1, 17},
		{2, 20},
	} {
		det := &Detector{Rerank: packed, RerankVersion: tc.version}
		det.native = newNativeShortlist(packed, tc.version == 2)
		scores := []float64{1.0, 0.5}
		if err := nativeAdjustShortlist(context.Background(), scores, query, det); err != nil {
			t.Fatalf("version %d: %v", tc.version, err)
		}
		fit := det.native.last.Load()
		if fit == nil || len(fit.blocks) != tc.blocks {
			t.Fatalf("version %d: fit blocks = %v, want %d", tc.version, fit, tc.blocks)
		}
	}
}

func TestDescribeGroupBlockLayout(t *testing.T) {
	answers := [][]int{pseudoNumbers(1, 80), pseudoNumbers(2, 80), pseudoNumbers(3, 80)}
	v1 := describeGroup(answers, false)
	if len(v1) != 20 {
		t.Fatalf("descriptor has %d blocks", len(v1))
	}
	if len(v1[0]) != 3*Dimension || len(v1[15]) != 75 || len(v1[16]) != 123 {
		t.Fatalf("unexpected v1 block sizes: b0=%d b15=%d b16=%d", len(v1[0]), len(v1[15]), len(v1[16]))
	}
	if len(v1[17]) != 0 || len(v1[18]) != 0 || len(v1[19]) != 0 {
		t.Fatal("v1 descriptor must not contain transition blocks")
	}
	v2 := describeGroup(answers, true)
	if len(v2[17]) != 300 || len(v2[18]) != 375 || len(v2[19]) != 72 {
		t.Fatalf("unexpected v2 transition sizes: %d %d %d", len(v2[17]), len(v2[18]), len(v2[19]))
	}
	for blockIndex, block := range v2 {
		for _, v := range block {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("block %d contains non-finite value", blockIndex)
			}
		}
	}
}
