package behavior

import (
	"strings"
	"testing"
)

// highlightFingerprintResult 造一条 scorable 的指纹结果。
func highlightFingerprintResult(probability float64, declaredRank int, lowConfidence bool) Result {
	return Result{
		ProbeID: ProbeFingerprint,
		OK:      true,
		Data: map[string]any{
			"fingerprint_decision":        "scorable",
			"fingerprint_prediction":      "claude-opus-4-6",
			"fingerprint_prediction_name": "Claude Opus 4.6",
			"fingerprint_probability":     probability,
			"fingerprint_declared_rank":   declaredRank,
			"fingerprint_low_confidence":  lowConfidence,
		},
	}
}

func highlightByKind(highlights []ViewHighlight, kind string) (ViewHighlight, bool) {
	for _, h := range highlights {
		if h.Kind == kind {
			return h, true
		}
	}
	return ViewHighlight{}, false
}

// 顺序固定：指纹在前（带百分比），来源线索在后（不带百分比）。
// 退役探针的要点类别（tokenizer/system_prompt/signature）不再生成。
func TestHighlightsOrderFingerprintThenProvenance(t *testing.T) {
	report := Report{
		RequestedModel:    "claude-opus-4-6",
		RequestedFamilies: []string{"anthropic"},
		Results:           []Result{highlightFingerprintResult(0.82, 1, false)},
		Provenance: ProvenanceSummary{
			Hints:    []ProvenanceHint{{Platform: "aws_bedrock", Strength: "strong", Code: "response_id_bedrock", Evidence: "msg_bdrk_"}},
			Observed: 3,
		},
	}
	highlights := ToView(report).Highlights

	wantOrder := []string{"fingerprint", "provenance"}
	if len(highlights) != len(wantOrder) {
		t.Fatalf("highlights = %+v, want %d lines", highlights, len(wantOrder))
	}
	for i, kind := range wantOrder {
		if highlights[i].Kind != kind {
			t.Fatalf("highlight[%d] = %q, want %q", i, highlights[i].Kind, kind)
		}
	}

	fingerprint := highlights[0]
	if fingerprint.Percent == nil || *fingerprint.Percent != 82 {
		t.Fatalf("fingerprint percent = %v, want 82", fingerprint.Percent)
	}
	if fingerprint.Tone != viewToneOK || !strings.Contains(fingerprint.Text, "Claude Opus 4.6") {
		t.Fatalf("fingerprint highlight = %+v", fingerprint)
	}
	if highlights[1].Percent != nil {
		t.Fatalf("%s must not carry a percent: %+v", highlights[1].Kind, highlights[1])
	}

	// 措辞硬规矩：不说真伪、不说官方正品、不说已验真。
	for _, h := range highlights {
		for _, banned := range []string{"已验真", "官方正品", "是假模型", "是真模型"} {
			if strings.Contains(h.Text, banned) {
				t.Fatalf("highlight %q 用了禁用措辞 %q", h.Text, banned)
			}
		}
	}
}

// 指纹与声明不是同一个：tone=warn，文字要多说一句；低置信再补一句。
func TestHighlightsFingerprintMismatchAndLowConfidence(t *testing.T) {
	report := Report{
		RequestedModel:    "claude-opus-4-6",
		RequestedFamilies: []string{"anthropic"},
		Results:           []Result{highlightFingerprintResult(0.55, 3, true)},
	}
	highlights := ToView(report).Highlights
	h, ok := highlightByKind(highlights, "fingerprint")
	if !ok {
		t.Fatal("missing fingerprint highlight")
	}
	if h.Tone != viewToneWarn {
		t.Fatalf("tone = %q, want warn", h.Tone)
	}
	if !strings.Contains(h.Text, "和声明的不是同一个") || !strings.Contains(h.Text, "（把握不大）") {
		t.Fatalf("text = %q", h.Text)
	}
}

// 没跑的项、数据不够的项一行都不出。
func TestHighlightsSkipProbesWithoutData(t *testing.T) {
	// 什么都没跑：没有任何要点。
	if highlights := ToView(Report{RequestedModel: "gpt-5.6"}).Highlights; len(highlights) != 0 {
		t.Fatalf("highlights = %+v, want none", highlights)
	}

	// 指纹样本不足（partial）不该说"最像 X"：那是在拿样本不足冒充结论。
	partial := Result{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{
		"fingerprint_decision":        "partial",
		"fingerprint_prediction_name": "Claude Opus 4.6",
	}}
	if _, ok := highlightByKind(ToView(Report{Results: []Result{partial}}).Highlights, "fingerprint"); ok {
		t.Fatal("partial 指纹不该出要点")
	}

	// 一条信封都没抄到（Observed=0）：不能说"没发现转售线索"，一行都不出。
	if _, ok := highlightByKind(ToView(Report{Provenance: ProvenanceSummary{Observed: 0}}).Highlights, "provenance"); ok {
		t.Fatal("Observed=0 时不该出 provenance 要点")
	}
}

// 可疑来源：warn + 中文平台名；没线索但有分母：info。
func TestHighlightsProvenanceTones(t *testing.T) {
	suspicious := Report{Provenance: ProvenanceSummary{
		Hints:    []ProvenanceHint{{Platform: "aws_kiro", Strength: "strong", Code: "model_prefix_kiro", Evidence: "kiro-x"}},
		Observed: 2,
	}}
	h, ok := highlightByKind(ToView(suspicious).Highlights, "provenance")
	if !ok {
		t.Fatal("missing provenance highlight")
	}
	if h.Tone != viewToneWarn || !strings.Contains(h.Text, "Kiro（AWS）") {
		t.Fatalf("highlight = %+v", h)
	}

	clean := Report{Provenance: ProvenanceSummary{Observed: 4}}
	h, ok = highlightByKind(ToView(clean).Highlights, "provenance")
	if !ok {
		t.Fatal("missing provenance highlight for a clean but observed run")
	}
	if h.Tone != viewToneInfo || h.Text != "没发现转售线索" {
		t.Fatalf("highlight = %+v", h)
	}

	// 中途换模型这条 platform 为空，但它有话可说。
	switched := Report{Provenance: ProvenanceSummary{
		Hints:    []ProvenanceHint{{Platform: "", Strength: "medium", Code: "model_switch_mid_stream", Evidence: "a → b"}},
		Observed: 1,
	}}
	h, _ = highlightByKind(ToView(switched).Highlights, "provenance")
	if !strings.Contains(h.Text, "中途换了模型") {
		t.Fatalf("highlight = %+v", h)
	}
}

// 退役探针的结果不产出任何要点（旧报告结构喂进来也不复活旧行）。
func TestHighlightsNoRetiredProbeLines(t *testing.T) {
	report := Report{Results: []Result{
		{ProbeID: ProbeID("signature"), OK: true, Data: map[string]any{}},
		{ProbeID: ProbeID("system_prompt"), OK: true, Data: map[string]any{"refused": true}},
		{ProbeID: ProbeID("tokenizer_id"), OK: true, Data: map[string]any{"top_lab": "OpenAI"}},
	}}
	if highlights := ToView(report).Highlights; len(highlights) != 0 {
		t.Fatalf("退役探针不应出要点, 得到 %+v", highlights)
	}
}
