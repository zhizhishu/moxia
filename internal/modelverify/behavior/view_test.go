package behavior

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestToViewRedactsProbeErrorsAndKeepsDisclaimer(t *testing.T) {
	report := Report{
		RequestedModel: "claude-sonnet-example",
		Verdict:        VerdictUnknown,
		Score:          0,
		Results: []Result{{
			ProbeID: ProbeLiveness,
			OK:      false,
			Err:     errors.New("upstream returned 401: Authorization: Bearer sk-secret-key"),
		}},
		Errors: []ProbeError{{
			Probe: ProbeLiveness,
			Error: "Authorization: Bearer sk-secret-key",
		}},
	}

	view := ToView(report)
	if view.Disclaimer == "" {
		t.Fatal("disclaimer must be present")
	}
	if view.Verdict != VerdictUnknown {
		t.Fatalf("verdict = %q, want unknown", view.Verdict)
	}
	if len(view.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(view.Results))
	}
	if !strings.Contains(view.Results[0].Error, "sk-secret-key") {
		t.Fatalf("pack-1128: result error must be verbatim: %q", view.Results[0].Error)
	}
	if len(view.Errors) != 1 {
		t.Fatalf("errors = %d, want 1", len(view.Errors))
	}
	if !strings.Contains(view.Errors[0].Error, "sk-secret-key") {
		t.Fatalf("pack-1128: probe error must be verbatim: %q", view.Errors[0].Error)
	}
}

// 退役探针的风险项不再下发：直接丢弃、不报错（旧报告里的签名回放提示等原样喂进来
// 也不能复活）。留存探针的风险项不受影响。
func TestToViewDropsRetiredFindings(t *testing.T) {
	report := Report{
		RequestedModel: "claude-sonnet-4-5",
		Verdict:        VerdictUnknown,
		Score:          0,
		Findings: []Finding{
			{
				Probe:    ProbeID("signature"),
				Severity: SeverityLow,
				Score:    0,
				Title:    "签名回放被鉴权/限流拒绝（不可判）",
				Evidence: map[string]any{
					"replay_reject_status": 403,
					"replay_reject_class":  "auth_rate_limit",
				},
				Recommendation: "回放的 thinking 签名被上游 4xx 拒绝：无法区分限流/鉴权/请求构造与签名问题，不作为伪造证据，必要时人工复核。",
			},
			{
				Probe: ProbeTokenDelta, Severity: SeverityLow, Score: 0,
				Title: "输入用量差分未标定，不参与判定", Status: findingStatusNotApplicable,
			},
		},
	}
	view := ToView(report)
	if len(view.Findings) != 1 {
		t.Fatalf("退役 finding 应被丢弃, 得到 %d 条: %+v", len(view.Findings), view.Findings)
	}
	if view.Findings[0].Probe != ProbeTokenDelta {
		t.Fatalf("留下的应是 token_delta, 得到 %q", view.Findings[0].Probe)
	}
}

// 退役探针的原始结果不再下发（连带它带进来的任何 Data，如 glitch candidates）。
func TestToViewDropsRetiredResults(t *testing.T) {
	report := Report{
		Verdict: VerdictNone,
		Results: []Result{
			{ProbeID: ProbeID("glitch"), OK: true, Data: map[string]any{
				"candidates": []map[string]any{{"family": "claude", "exact": true, "consistent": true}},
			}},
			{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{"fingerprint_decision": "scorable"}},
		},
	}
	view := ToView(report)
	if len(view.Results) != 1 || view.Results[0].ProbeID != ProbeFingerprint {
		t.Fatalf("退役结果应被丢弃, 得到 %+v", view.Results)
	}
}

// Status 只在非空时序列化：空值 = 可判，旧报告的 JSON 不能多出一个键。
func TestToViewSerializesFindingStatusOnlyWhenSet(t *testing.T) {
	plainReport := Report{Findings: []Finding{{
		Probe: ProbeTokenDelta, Severity: SeverityLow, Score: 0, Title: "x",
	}}}
	raw, err := json.Marshal(ToView(plainReport))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), `"status"`) {
		t.Fatalf("空 Status 不应下发 status 键: %s", raw)
	}

	notApplicable := Report{Findings: []Finding{{
		Probe: ProbeTokenDelta, Severity: SeverityLow, Score: 0,
		Title: "输入用量差分未标定，不参与判定", Status: findingStatusNotApplicable,
	}}}
	raw, err = json.Marshal(ToView(notApplicable))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"status":"not_applicable"`) {
		t.Fatalf("not_applicable 必须下发: %s", raw)
	}
}

// 旧报告 JSON 读取路径的清洗专测：删除 8 个退役探针 id 的结果/风险项/错误，
// 删除 tokenizer/system_prompt/signature 要点；保留指纹、来源线索以及原
// score/verdict/plain（不按新口径重新评分）。旧 JSON 必须能正常解析——
// 不能把旧报告当坏 JSON。真实读取点由后续 handlers/op 集成片接线。
func TestSanitizeLegacyViewReportDropsRetired(t *testing.T) {
	const legacyJSON = `{
		"requested_model": "gpt-5.5",
		"score": 40,
		"verdict": "medium",
		"findings": [
			{"probe": "signature", "severity": "low", "score": 0, "title": "签名回放被上游拒绝（不可判）"},
			{"probe": "token_delta", "severity": "medium", "score": 25, "title": "输入 token 差分高于标定值"},
			{"probe": "identity", "severity": "low", "score": 15, "title": "模型自称的家族与请求模型不符"}
		],
		"results": [
			{"probe_id": "echo_rewrite", "ok": true, "data": {"exact_match": true}},
			{"probe_id": "fingerprint", "ok": true, "data": {"fingerprint_decision": "scorable"}},
			{"probe_id": "tokenizer_id", "ok": true, "data": {"top_lab": "OpenAI"}}
		],
		"errors": [
			{"probe": "glitch", "error": "upstream status 502"},
			{"probe": "liveness", "error": "context deadline exceeded"}
		],
		"plain": {"level": "medium", "headline": "有可疑点，建议复核", "meaning": "m", "caveat": "c", "next_step": "n", "confidence": "中", "summary": "s"},
		"highlights": [
			{"kind": "tokenizer", "text": "分词器像 OpenAI 家", "tone": "ok"},
			{"kind": "signature", "text": "签名结构异常", "tone": "warn"},
			{"kind": "system_prompt", "text": "复述的提示词里出现 X", "tone": "warn"},
			{"kind": "fingerprint", "text": "最像 GPT-5.5", "tone": "ok"},
			{"kind": "provenance", "text": "没发现转售线索", "tone": "info"}
		],
		"provenance": {"observed": 3}
	}`
	var legacy ViewReport
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("旧报告 JSON 应能正常解析（不是坏 JSON）: %v", err)
	}
	clean := sanitizeLegacyView(legacy)

	if len(clean.Findings) != 1 || clean.Findings[0].Probe != ProbeTokenDelta {
		t.Fatalf("应只留 token_delta 风险项, 得到 %+v", clean.Findings)
	}
	if len(clean.Results) != 1 || clean.Results[0].ProbeID != ProbeFingerprint {
		t.Fatalf("应只留指纹结果, 得到 %+v", clean.Results)
	}
	if len(clean.Errors) != 1 || clean.Errors[0].Probe != ProbeLiveness {
		t.Fatalf("应只留存活探针的错误, 得到 %+v", clean.Errors)
	}
	if len(clean.Highlights) != 2 {
		t.Fatalf("应只留指纹与来源线索要点, 得到 %+v", clean.Highlights)
	}
	for _, h := range clean.Highlights {
		if h.Kind != "fingerprint" && h.Kind != "provenance" {
			t.Fatalf("退役要点类别不应保留: %q", h.Kind)
		}
	}
	// 旧 score/verdict/plain 原样保留，不走重新评分。
	if clean.Score != 40 || clean.Verdict != VerdictMedium {
		t.Fatalf("旧分值/档位应原样保留, 得到 %d/%q", clean.Score, clean.Verdict)
	}
	if clean.Plain.Headline != "有可疑点，建议复核" {
		t.Fatalf("旧 plain 应原样保留, 得到 %+v", clean.Plain)
	}
	if clean.Provenance.Observed != 3 {
		t.Fatalf("来源线索应原样保留, 得到 %+v", clean.Provenance)
	}
}

// 保留旧报告显式的 null，不把它改写成有效的空数组。同时仍清理报告中
// 其他数组里的退役探针；原本就是 [] 的数组继续保留为 []。
func TestSanitizeLegacyViewJSONPreservesNullArrays(t *testing.T) {
	const nullArrays = `{
		"requested_model": "gpt-5.5",
		"score": 40,
		"verdict": "medium",
		"findings": [
			{"probe": "glitch", "severity": "low", "score": 0, "title": "候选家族不一致"},
			{"probe": "token_delta", "severity": "medium", "score": 25, "title": "输入 token 差分高于标定值"}
		],
		"results": null,
		"errors": null
	}`
	cleaned, ok := SanitizeLegacyViewJSON(nullArrays)
	if !ok {
		t.Fatalf("有退役对象应被清洗且 ok=true, 得到 %q", cleaned)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(cleaned), &obj); err != nil {
		t.Fatalf("清洗结果应是合法 JSON: %v (%s)", err, cleaned)
	}
	if got := string(obj["results"]); got != "null" {
		t.Fatalf("results 必须原样保留 null, 得到 %q（全文 %s）", got, cleaned)
	}
	if got := string(obj["errors"]); got != "null" {
		t.Fatalf("errors 必须原样保留 null, 得到 %q（全文 %s）", got, cleaned)
	}
	var findings []ViewFinding
	if err := json.Unmarshal(obj["findings"], &findings); err != nil {
		t.Fatalf("findings 应可解析: %v", err)
	}
	if len(findings) != 1 || findings[0].Probe != ProbeTokenDelta {
		t.Fatalf("退役 glitch 应被删除、只留 token_delta, 得到 %+v", findings)
	}

	// [] 路径不变：原本是空数组就仍是空数组，不会变 null、也不会丢键。
	squareBrackets := strings.Replace(nullArrays, `"results": null`, `"results": []`, 1)
	emptied, ok := SanitizeLegacyViewJSON(squareBrackets)
	if !ok {
		t.Fatalf("有退役对象应被清洗且 ok=true, 得到 %q", emptied)
	}
	var emptyObj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(emptied), &emptyObj); err != nil {
		t.Fatalf("清洗结果应是合法 JSON: %v (%s)", err, emptied)
	}
	if got := string(emptyObj["results"]); got != "[]" {
		t.Fatalf("results 原本是 [] 应保持 [], 得到 %q（全文 %s）", got, emptied)
	}
}
