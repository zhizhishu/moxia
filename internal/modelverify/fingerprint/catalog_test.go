package fingerprint

import "testing"

const (
	// legacyBankBuiltAt / legacyModelCount 是上一版 83 模型制品（lm-detector @ 99c77bca），
	// 保留用于旧数据兼容校验；新制品由 reviewedBankBuiltAt 钉住。
	legacyBankBuiltAt = "2026-12-17T10:18:43.421Z"
	legacyModelCount  = 83
	// reviewedBankBuiltAt / reviewedModelCount 是当前审过的参考库（上游 main @ 10d6bf29，
	// 90 个模型 / 4357 条参考回答）。换库时这里与 data/README.md 必须一起改。
	reviewedBankBuiltAt = "2026-12-27T08:59:18.383Z"
	reviewedModelCount  = 90
)

func TestCatalogBankAndCalibrationStayPaired(t *testing.T) {
	det, err := LoadDetector()
	if err != nil {
		t.Fatal(err)
	}
	models, err := LoadModels()
	if err != nil {
		t.Fatal(err)
	}
	wantCount, wantResponses, wantRerankVersion := reviewedModelCount, 4357, 2
	added := map[string]struct {
		family string
		count  int
	}{
		"step-5": {"step", 36}, "ergo-1.0": {"ergo", 36}, "minimax-m4": {"minimax", 36}, "qwen4-35b-a3b": {"qwen", 36},
		"claude-opus-5.6": {"claude", 36}, "claude-sonnet-5.6": {"claude", 36}, "gemini-helium": {"gemini", 144},
		"hy4.1-flash": {"hunyuan", 72}, "kimi-k3.2-flash": {"kimi", 72},
		"mistral-5-flash": {"mistral", 36}, "mistral-5-nano": {"mistral", 36},
	}
	switch det.BankBuiltAt {
	case legacyBankBuiltAt:
		wantCount, wantResponses, wantRerankVersion = legacyModelCount, 3925, 0
		for id := range added {
			if id == "claude-opus-5.6" || id == "claude-sonnet-5.6" || id == "gemini-helium" ||
				id == "hy4.1-flash" || id == "kimi-k3.2-flash" || id == "mistral-5-flash" || id == "mistral-5-nano" {
				delete(added, id)
			}
		}
	case reviewedBankBuiltAt:
	default:
		t.Fatalf("unreviewed reference bank built_at %q", det.BankBuiltAt)
	}
	if models.BuiltAt != det.BankBuiltAt || models.ReferenceSHA256 != det.SourceReferenceSHA256 {
		t.Fatal("models.json and detector are not paired")
	}
	if len(models.Models) != wantCount || len(det.ModelIDs) != wantCount ||
		len(det.ResponseCounts) != wantCount {
		t.Fatalf("expected the reviewed %d-model snapshot: models=%d detector=%d counts=%d",
			wantCount, len(models.Models), len(det.ModelIDs), len(det.ResponseCounts))
	}
	// gemini-4 三兄弟样本数是 144：样本数变了，检测器的 response_counts 必须跟着变，否则配套校验就失效了。
	needed := map[string]bool{"gemini-4-argon": false, "gemini-4-carbon": false, "gemini-4-hydrogen": false}
	counts := map[string]int{"muse-ember-1.1": 36, "gpt-6.3-astra": 108, "deepseek-v4.1-flash-1214": 36}
	totalResponses := 0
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
		totalResponses += model.ResponseCount
		if want, ok := added[model.ID]; ok && model.Family == want.family && model.ResponseCount == want.count {
			delete(added, model.ID)
		}
	}
	if len(counts) != 0 || len(det.Rerank) != wantCount {
		t.Fatalf("incomplete %d-model snapshot: %v", wantCount, counts)
	}
	if totalResponses != wantResponses {
		t.Fatalf("expected %d reference answers, got %d", wantResponses, totalResponses)
	}
	for id, found := range needed {
		if !found {
			t.Errorf("missing paired Gemini 4 enrollment: %s", id)
		}
	}
	for id := range added {
		t.Errorf("missing new enrollment %s in the reviewed catalog", id)
	}
	if det.RerankVersion != wantRerankVersion {
		t.Fatalf("detector rerank_version = %d, want %d", det.RerankVersion, wantRerankVersion)
	}
	if det.Calibration == nil || det.Calibration.Binding.BaseSHA256 != det.BaseSHA256 ||
		det.Calibration.Binding.ReferenceSHA256 != models.ReferenceSHA256 ||
		len(det.Calibration.Binding.ModelIDs) != len(det.ModelIDs) {
		t.Fatal("calibration is not bound to the reviewed bank")
	}
	if wantRerankVersion == 2 && (det.Calibration.TransitionTau <= 0 || det.CalibrationSHA256 == nil) {
		t.Fatal("v2 calibration lacks transition_tau or calibration_sha256")
	}
	if wantRerankVersion != 2 && det.Calibration.TransitionTau != 0 {
		t.Fatal("legacy detector must not declare transition_tau")
	}
	for i, id := range det.ModelIDs {
		if det.Calibration.Binding.ModelIDs[i] != id {
			t.Fatalf("calibration model order differs at %d", i)
		}
	}
}
