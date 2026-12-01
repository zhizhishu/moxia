package behavior

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
)

// ViewReport 是给管理面板用的只读报告。
// 不落库；Result.Err 换成字符串，避免 JSON 丢错误。
type ViewReport struct {
	RequestedModel    string        `json:"requested_model"`
	RequestedFamilies []string      `json:"requested_families,omitempty"`
	Score             int           `json:"score"`
	Verdict           Verdict       `json:"verdict"`
	Findings          []ViewFinding `json:"findings"`
	Results           []ViewResult  `json:"results"`
	Errors            []ProbeError  `json:"errors"`
	Disclaimer        string        `json:"disclaimer"`
	// Plain 是同一份结论的"人话版"：标题、这意味着什么、不能说明什么、下一步。
	// 与 Verdict/Score 并存而不是替换，机器读档位、人读措辞。
	Plain PlainVerdict `json:"plain"`
	// Family 是从模型名推断出的主家族（openai/anthropic/qwen...），空串表示看不出。
	// 前端据此显示家族名并给出该家族特有的验真边界说明。
	Family string `json:"family,omitempty"`
	// Highlights 是结论顶部那几行「大白话要点」，按固定顺序生成：指纹 → 来源线索。
	// 没跑的项、没数据可说的项**一行都不出**——"没这一行"本身就是一个信号：
	// 不是每项都值得说一句。
	Highlights []ViewHighlight `json:"highlights"`
	// Provenance 是本次检测顺手抄到的来源线索汇总（见 provenance.go）。
	// Observed=0 表示一条信封都没抄到（没跑到出站成功那一步），
	// 此时不能说"没发现转售线索"。
	Provenance ProvenanceSummary `json:"provenance"`
}

// ViewHighlight 是一行「大白话要点」。
//
// 为什么由后端生成而不是前端拼：同一批结论会在结果页、历史详情、通知里各出现一次，
// 散在前端就会各写一套、慢慢漂移；而且「什么时候不该说话」（没跑的项、没命中的项
// 一律不出一行）属于判定口径，必须和评分层同源。
//
// 措辞守 plain.go 顶部的硬规矩：不说「真/假」、不说「官方正品」、不说「已验真」。
type ViewHighlight struct {
	// Kind 机器可读：fingerprint / provenance。
	Kind string `json:"kind"`
	// Text 一句话结论，直接展示。
	Text string `json:"text"`
	// Tone 取 ok / warn / info，前端据此选颜色。
	Tone string `json:"tone"`
	// Percent 只有「有参考概率」的指纹才给，其余必须为 nil——
	// 一个没有概率来源的数字比没有数字更误导。
	Percent *int `json:"percent,omitempty"`
}

// 要点行的语气档位。
const (
	viewToneOK   = "ok"
	viewToneWarn = "warn"
	viewToneInfo = "info"
)

// retiredHighlightKinds 是退役探针对应的要点类别。旧报告 JSON 里的这些行不再下发。
var retiredHighlightKinds = map[string]struct{}{
	"tokenizer":     {},
	"system_prompt": {},
	"signature":     {},
}

// ViewFinding 是一条风险项的 JSON 形态。
type ViewFinding struct {
	Probe          ProbeID        `json:"probe"`
	Severity       Severity       `json:"severity"`
	Score          int            `json:"score"`
	Title          string         `json:"title"`
	Evidence       map[string]any `json:"evidence,omitempty"`
	Recommendation string         `json:"recommendation,omitempty"`
	// PlainEvidence 一两句人话证据，给 tooltip / 行展开用；空则前端退回 Title。
	PlainEvidence string `json:"plain_evidence,omitempty"`
	// Status 缺省省略：旧报告的 JSON 保持逐字节不变；not_applicable 表示只作提示。
	Status string `json:"status,omitempty"`
}

// ViewResult 是单探针原始结果的 JSON 形态。
type ViewResult struct {
	ProbeID ProbeID        `json:"probe_id"`
	OK      bool           `json:"ok"`
	Data    map[string]any `json:"data,omitempty"`
	Error   string         `json:"error,omitempty"`
}

const viewDisclaimer = "检查结果提供参考，不等同模型真实性证明；行为比对与用量线索仅为参考。"

// ToView 把内存报告转成可下发的 JSON 视图，错误串走密钥脱敏。
func ToView(report Report) ViewReport {
	// 旧报告兼容：先过滤退役探针的 findings/results/errors，再计数——
	// 评分口径（usable）与文案计数都必须用过滤后的集合，不能只在输出末尾删行。
	results := dropRetiredResults(report.Results)
	findings := dropRetiredFindings(report.Findings)
	probeErrors := dropRetiredProbeErrors(report.Errors)
	out := ViewReport{
		RequestedModel:    report.RequestedModel,
		RequestedFamilies: report.RequestedFamilies,
		Score:             report.Score,
		Verdict:           report.Verdict,
		Disclaimer:        viewDisclaimer,
		Findings:          make([]ViewFinding, 0, len(findings)),
		Results:           make([]ViewResult, 0, len(results)),
		Errors:            make([]ProbeError, 0, len(probeErrors)),
	}
	for _, f := range findings {
		out.Findings = append(out.Findings, ViewFinding{
			Probe:          f.Probe,
			Severity:       f.Severity,
			Score:          f.Score,
			Title:          f.Title,
			Evidence:       jsonSafeMap(f.Evidence),
			Recommendation: f.Recommendation,
			PlainEvidence:  plainEvidenceFor(f),
			Status:         f.Status,
		})
	}
	for _, res := range results {
		item := ViewResult{
			ProbeID: res.ProbeID,
			OK:      res.OK,
			Data:    jsonSafeMap(res.Data),
		}
		if res.Err != nil {
			item.Error = res.Err.Error()
		}
		out.Results = append(out.Results, item)
	}
	for _, e := range probeErrors {
		out.Errors = append(out.Errors, ProbeError{
			Probe: e.Probe,
			Error: e.Error,
		})
	}

	// 人话结论。usable 只数"真正拿到可判读样本"的探针：跑挂的、被拒答的
	// 都不算，否则一个挂了三条探针的渠道会看起来像"查过了"。
	//
	// 🔴 判据必须和 score.go 里算 usable 的那套一致，否则会出现
	// 「评分按 A 口径落到 none、文案按 B 口径说'查过没问题'」的分裂。
	// 这里刻意复用同一个函数，而不是各写一遍。
	// probeCountsTowardVerdictFor 额外带一层家族校验：未标定家族的旧差分样本不计入。
	usable := 0
	for _, res := range results {
		if probeCountsTowardVerdictFor(res, report.RequestedFamilies) {
			usable++
		}
	}
	out.Family = PrimaryFamily(report.RequestedFamilies)
	out.Plain = PlainVerdictFor(
		report.Verdict, report.Score, CountScoredFindings(findings), usable, out.Family,
	)
	// 来源线索与要点：两者都由 report 自己派生，不下发任何原值（只有类别/前缀）。
	out.Provenance = report.Provenance
	out.Highlights = highlightsFor(report)
	return out
}

// sanitizeLegacyView 清洗**旧报告 JSON**（ViewReport 形态）的读取路径：
// 删除 8 个退役探针 id 的结果、风险项和错误，删除 tokenizer/system_prompt/signature
// 要点；保留指纹、来源线索以及原 score/verdict/plain——不按新口径重新评分。
// 真实读取点（最新卡片/详情/日志报告）由后续 handlers/op 集成片接入本函数；
// hlwy 独立入口不走行为清洗。
func sanitizeLegacyView(v ViewReport) ViewReport {
	v.Findings = dropRetiredViewFindings(v.Findings)
	v.Results = dropRetiredViewResults(v.Results)
	v.Errors = dropRetiredProbeErrors(v.Errors)
	highlights := make([]ViewHighlight, 0, len(v.Highlights))
	for _, h := range v.Highlights {
		if _, ok := retiredHighlightKinds[h.Kind]; ok {
			continue
		}
		highlights = append(highlights, h)
	}
	v.Highlights = highlights
	return v
}

// SanitizeLegacyViewReport 是 sanitizeLegacyView 的导出入口：handlers/op 的旧报告
// 读取路径在反序列化后用它清洗退役内容。只过滤 8 个退役探针 id 与 3 个退役要点
// 类别（tokenizer/system_prompt/signature），不重算 verdict/score/plain；
// hlwy 等非 behavior 形态的报告绝不能走这里。
func SanitizeLegacyViewReport(v ViewReport) ViewReport {
	return sanitizeLegacyView(v)
}

// SanitizeLegacyViewJSON 在不丢未知字段的前提下清洗旧报告 JSON。
// 只处理 JSON object；hlwy（kind=hlwy_compare 或带 baseline_comparison）与坏 JSON
// 返回 ok=false，调用方必须原样透传。behavior/疑似 behavior 报告按 RawMessage
// 重编码：未删除的字段与数组条目逐字节保留（含超出 float64 精度的大整数），
// 不会经 map[string]any 或 ViewReport struct 被裁掉/改数。返回值 ok=true 表示
// 可以安全使用返回文本。
func SanitizeLegacyViewJSON(report string) (string, bool) {
	if strings.TrimSpace(report) == "" {
		return report, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(report), &obj); err != nil || obj == nil {
		return report, false
	}
	var kind string
	if raw, ok := obj["kind"]; ok {
		_ = json.Unmarshal(raw, &kind)
	}
	if kind == "hlwy_compare" {
		return report, false
	}
	if _, ok := obj["baseline_comparison"]; ok {
		return report, false
	}

	touched := false
	filterObjects := func(key, idField string, retired func(string) bool) {
		raw, ok := obj[key]
		if !ok {
			return
		}
		// null 不是有效的结果数组。跳过该键，避免重建过滤结果时把它写成 []。
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return
		}
		touched = true
		out := make([]json.RawMessage, 0, len(items))
		for _, item := range items {
			var entry map[string]json.RawMessage
			if json.Unmarshal(item, &entry) == nil {
				var id string
				if rawID, ok := entry[idField]; ok {
					_ = json.Unmarshal(rawID, &id)
				}
				if retired(id) {
					continue
				}
			}
			out = append(out, item)
		}
		if b, err := json.Marshal(out); err == nil {
			obj[key] = b
		}
	}
	filterObjects("findings", "probe", func(id string) bool { return retiredProbeID(ProbeID(id)) })
	filterObjects("results", "probe_id", func(id string) bool { return retiredProbeID(ProbeID(id)) })
	filterObjects("errors", "probe", func(id string) bool { return retiredProbeID(ProbeID(id)) })
	filterObjects("highlights", "kind", func(id string) bool {
		_, ok := retiredHighlightKinds[id]
		return ok
	})
	if !touched {
		return report, false
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return report, false
	}
	return string(b), true
}

// dropRetiredFindings 过滤退役探针的风险项（Report 形态，ToView 防御用）。
func dropRetiredFindings(findings []Finding) []Finding {
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		if retiredProbeID(f.Probe) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// dropRetiredProbeErrors 过滤退役探针的错误条目。
func dropRetiredProbeErrors(errors []ProbeError) []ProbeError {
	out := make([]ProbeError, 0, len(errors))
	for _, e := range errors {
		if retiredProbeID(e.Probe) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// dropRetiredViewFindings 过滤退役探针的风险项（ViewReport 形态）。
func dropRetiredViewFindings(findings []ViewFinding) []ViewFinding {
	out := make([]ViewFinding, 0, len(findings))
	for _, f := range findings {
		if retiredProbeID(f.Probe) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// dropRetiredViewResults 过滤退役探针的结果（ViewReport 形态）。
func dropRetiredViewResults(results []ViewResult) []ViewResult {
	out := make([]ViewResult, 0, len(results))
	for _, r := range results {
		if retiredProbeID(r.ProbeID) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// highlightsFor 按固定顺序生成「大白话要点」。
//
// 顺序不是随意的：指纹是拿得到数据的硬指标（带百分比），放前面；
// 来源线索是环境证据，放后面。退役探针不再出要点。
func highlightsFor(report Report) []ViewHighlight {
	out := make([]ViewHighlight, 0, 2)
	if h, ok := fingerprintHighlight(report); ok {
		out = append(out, h)
	}
	if h, ok := provenanceHighlight(report.Provenance); ok {
		out = append(out, h)
	}
	return out
}

// fingerprintHighlight：最像哪个型号 + 库内相对置信度。
//
// 只用 scorable 那结论：partial 只有排名没有置信度，把它当“最像 X”说出去
// 就是拿样本不足的结果冒充结论。
func fingerprintHighlight(report Report) (ViewHighlight, bool) {
	res, ok := reportResult(report, ProbeFingerprint)
	if !ok || !probeCountsAsUsable(res) {
		return ViewHighlight{}, false
	}
	name := stringOf(res.Data, "fingerprint_prediction_name")
	if name == "" {
		name = stringOf(res.Data, "fingerprint_prediction")
	}
	if name == "" {
		return ViewHighlight{}, false
	}
	h := ViewHighlight{Kind: "fingerprint", Tone: viewToneOK, Text: "最像 " + name}
	if rank := intOf(res.Data, "fingerprint_declared_rank"); rank > 0 && rank != 1 {
		h.Tone = viewToneWarn
		h.Text += "，和声明的不是同一个"
	}
	if boolOf(res.Data, "fingerprint_low_confidence") {
		h.Text += "（把握不大）"
	}
	if probability, ok := floatOf(res.Data, "fingerprint_probability"); ok {
		h.Percent = percentOf(probability)
	}
	return h, true
}

// provenanceHighlight：主动检测顺手抄到的来源线索。
//
// 三种情况必须分开：
//   - 有强/中线索 → “疑似 X”（warn）；
//   - 没线索但确实抄到了信封 → “没发现转售线索”（info），这是有分母的结论；
//   - Observed=0（一条信封都没抄到）→ 一行都不出。
//
// 把后两者泥在一起，一个挂掉的渠道会显示成“没发现转售线索”，那是假绿。
func provenanceHighlight(summary ProvenanceSummary) (ViewHighlight, bool) {
	if hint, ok := summary.topHint(); ok {
		return ViewHighlight{
			Kind: "provenance",
			Tone: viewToneWarn,
			Text: "疑似 " + ProvenancePlatformText(hint.Platform),
		}, true
	}
	if summary.Observed > 0 {
		return ViewHighlight{Kind: "provenance", Tone: viewToneInfo, Text: "没发现转售线索"}, true
	}
	return ViewHighlight{}, false
}

// reportResult 在报告里找某条探针的结果。
func reportResult(report Report, id ProbeID) (Result, bool) {
	for _, res := range report.Results {
		if res.ProbeID == id {
			return res, true
		}
	}
	return Result{}, false
}

// percentOf 把 0~1 的概率换成展示用的 0~100 整数百分比（四舍五入）。
//
// 夹到 0~100：概率本该落在区间内，真出现越界值宁可按边界展示，
// 也不要把 123% 这种东西放到界面上。
func percentOf(probability float64) *int {
	if probability < 0 {
		probability = 0
	}
	if probability > 1 {
		probability = 1
	}
	n := int(math.Round(probability * 100))
	return &n
}

// plainEvidenceFor 把一条 Finding 收成一两句人话（不重复 Title）。
func plainEvidenceFor(f Finding) string {
	if f.Recommendation != "" {
		return f.Recommendation
	}
	return f.Title
}

func jsonSafeMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return map[string]any{"_omitted": "unserializable"}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}
