package fingerprint

import "testing"

// reviewedModelCount 是当前审过的参考库模型数（上游 main @ 99c77bca，库 built_at
// 2026-12-17T10:18:43.421Z）。换库时这里与 data/README.md 必须一起改。
const reviewedModelCount = 83

func TestCatalogBankAndCalibrationStayPaired(t *testing.T) {
	det, err := LoadDetector()
	if err != nil {
		t.Fatal(err)
	}
	models, err := LoadModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models.Models) != reviewedModelCount || len(det.ModelIDs) != reviewedModelCount ||
		len(det.ResponseCounts) != reviewedModelCount {
		t.Fatalf("expected the reviewed %d-model snapshot: models=%d detector=%d counts=%d",
			reviewedModelCount, len(models.Models), len(det.ModelIDs), len(det.ResponseCounts))
	}
	// gemini-4 三兄弟本轮样本数是 144（上一轮快照里是 36）：
	// 样本数变了，检测器的 response_counts 必须跟着变，否则配套校验就失效了。
	needed := map[string]bool{"gemini-4-argon": false, "gemini-4-carbon": false, "gemini-4-hydrogen": false}
	// 本轮新入库的四个身份：库里出现、家族正确、各 36 条。
	added := map[string]string{
		"step-5": "step", "ergo-1.0": "ergo", "minimax-m4": "minimax", "qwen4-35b-a3b": "qwen",
	}
	counts := map[string]int{"muse-ember-1.1": 36, "gpt-6.3-astra": 108, "deepseek-v4.1-flash-1214": 36}
	for i, model := range models.Models {
		if model.ID == "openpangu-2.0-pro" || model.ID == "openpangu-2.0-flash" {
			t.Fatalf("retired identity %s", model.ID)
		}
		if n, ok := counts[model.ID]; ok {
			if model.ResponseCount != n {
				t.Fatalf("%s: %d != %d", model.ID, model.ResponseCount, n)
			}
			delete(counts, model.ID)
		}
		if model.ID != det.ModelIDs[i] || model.ResponseCount != det.ResponseCounts[i] {
			t.Fatalf("model %d does not match detector ordering/counts: %+v", i, model)
		}
		if _, ok := needed[model.ID]; ok {
			needed[model.ID] = model.Family == "gemini" && model.ResponseCount == 144
		}
		if family, ok := added[model.ID]; ok && model.Family == family && model.ResponseCount == 36 {
			delete(added, model.ID)
		}
	}
	if len(counts) != 0 || len(det.Rerank) != 83 {
		t.Fatalf("incomplete 83-model snapshot: %v", counts)
	}
	for id, found := range needed {
		if !found {
			t.Errorf("missing paired Gemini 4 enrollment: %s", id)
		}
	}
	for id := range added {
		t.Errorf("missing new enrollment %s in the reviewed catalog", id)
	}
	if det.Calibration == nil || det.Calibration.Binding.BaseSHA256 != det.BaseSHA256 ||
		det.Calibration.Binding.ReferenceSHA256 != models.ReferenceSHA256 ||
		len(det.Calibration.Binding.ModelIDs) != len(det.ModelIDs) {
		t.Fatal("calibration is not bound to the reviewed bank")
	}
	for i, id := range det.ModelIDs {
		if det.Calibration.Binding.ModelIDs[i] != id {
			t.Fatalf("calibration model order differs at %d", i)
		}
	}
}
