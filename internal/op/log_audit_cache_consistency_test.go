package op

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

// 「检测结论写回」写完数据库就完事，内存缓存里的同一条日志还是旧的 ——
// 详情接口优先读缓存，于是刚检测完的那一行，详情页仍然是「没检测过」。
//
// 【缺陷形态】一次检测结束时的实际顺序是：
//  1. op.RelayLogMarkAudited 单条 UPDATE，把 verdict/score/finding_n/report 写进库
//  2. 该行的内存副本（relayLogCache）**一个字段都没动**
//  3. 前端调 GET /api/v1/log/{id} → RelayLogGetByID 先扫 relayLogCache，
//     命中就 return —— 返回的是没有 verdict、没有 report 的旧结构
//  4. 要么等缓存的这条被挤出（默认上限内可能几小时），要么重启进程，才看得见
//
// 用户看到的现象：点了「检测」，转圈结束，弹窗里徽标还是空的。
// 于是「检测结论回写日志行」这条链路在**最快的路径上**等于没做。
//
// 【为什么这条测试要真的走一遍 MarkAudited】缺陷不在 MarkAudited 里，也不在
// GetByID 里 —— 两个函数各自看都正确（一个诚实地写库，一个诚实地读缓存）。
// 错的是它们之间的**一致性缺口**。只测任一函数永远抓不到。

// seedCachedLog 造一条「已落库 + 已在缓存」的日志，返回它的 id。
func seedCachedLog(t *testing.T) int64 {
	t.Helper()
	return seedCachedLogWith(t, 9_000_001, "", 0, "")
}

// seedCachedLogWith 与 seedCachedLog 同形，但可以带上一条既有的检测结论/报告。
//
// 历史行就是这个形态：旧版本落库时把退役探针的结论一并写了进去。用例需要造出这种
// 存量数据，才能验证读路径把它们挡在下发之外。
func seedCachedLogWith(t *testing.T, id int64, verdict string, score int, report string) int64 {
	t.Helper()
	ctx := setupRelayLogTest(t)

	// ID 是 autoIncrement:false，必须自己给；否则 Create 不报错但 ID 留 0，
	// 后续按 id 取行全都 record not found（第一版就是这么假绿的）。
	row := model.RelayLog{
		ID:                id,
		Time:              1,
		RequestEndpoint:   "chat",
		RequestModelName:  "cache-consistency-model",
		ActualModelName:   "cache-consistency-model",
		ChannelId:         1,
		ChannelName:       "upstream.example",
		TotalAttempts:     1,
		RequestContent:    "{}",
		ResponseContent:   "{}",
		ModelAuditVerdict: verdict,
		ModelAuditScore:   score,
		ModelAuditReport:  report,
	}
	if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatalf("造日志行: %v", err)
	}

	// 把它放进内存缓存 —— 模拟"这条日志正是刚产生、还热在缓存里的那条"。
	relayLogCacheLock.Lock()
	relayLogCache = append(relayLogCache, row)
	relayLogCacheLock.Unlock()

	t.Cleanup(func() {
		relayLogCacheLock.Lock()
		kept := relayLogCache[:0]
		for _, item := range relayLogCache {
			if item.ID != row.ID {
				kept = append(kept, item)
			}
		}
		relayLogCache = kept
		relayLogCacheLock.Unlock()
		_ = db.GetDB().WithContext(context.Background()).Delete(&model.RelayLog{}, row.ID).Error
	})

	return row.ID
}

// 检测结论写回之后，详情接口（缓存路径）必须看得到它。
//
// 这是 model_audit_report 在界面上永远空白的根因：不是前端没画，
// 是它拿到的数据本来就是空的。
func TestAuditMarkIsVisibleThroughDetailCachePath(t *testing.T) {
	id := seedCachedLog(t)
	ctx := context.Background()

	const reportJSON = `{"verdict":"high","score":42,"plain":{"title":"看着像换过模型"}}`
	if err := RelayLogMarkAudited(ctx, id, "high", 42, 3, "manual", reportJSON); err != nil {
		t.Fatalf("RelayLogMarkAudited: %v", err)
	}

	got, err := RelayLogGetByID(ctx, id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}

	if got.ModelAuditVerdict != "high" {
		t.Fatalf("检测结论写回后，详情接口仍读到 verdict=%q（期望 high）。"+
			"这条日志还在内存缓存里，缓存副本没被同步 —— 用户点完检测，弹窗里徽标依然是空的",
			got.ModelAuditVerdict)
	}
	if got.ModelAuditScore != 42 {
		t.Fatalf("详情接口读到 score=%d（期望 42）：结论字段没同步进缓存", got.ModelAuditScore)
	}
	if got.ModelAuditReport != reportJSON {
		t.Fatalf("详情接口读到 report=%q（期望完整报告）：前端就算想画明细也拿不到数据", got.ModelAuditReport)
	}
}

// 缓存被挤出之后走数据库路径，结论当然要在 —— 这条守住"别为了修缓存把库写坏"。
func TestAuditMarkSurvivesAfterCacheEviction(t *testing.T) {
	id := seedCachedLog(t)
	ctx := context.Background()

	const reportJSON = `{"verdict":"medium","score":11}`
	if err := RelayLogMarkAudited(ctx, id, "medium", 11, 1, "manual", reportJSON); err != nil {
		t.Fatalf("RelayLogMarkAudited: %v", err)
	}

	// 模拟缓存被挤出。
	relayLogCacheLock.Lock()
	kept := relayLogCache[:0]
	for _, item := range relayLogCache {
		if item.ID != id {
			kept = append(kept, item)
		}
	}
	relayLogCache = kept
	relayLogCacheLock.Unlock()

	got, err := RelayLogGetByID(ctx, id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	if got.ModelAuditVerdict != "medium" || got.ModelAuditScore != 11 || got.ModelAuditReport != reportJSON {
		t.Fatalf("走出缓存后结论丢失: verdict=%q score=%d report=%q",
			got.ModelAuditVerdict, got.ModelAuditScore, got.ModelAuditReport)
	}
}

// 下面这段守的是「详情接口下发前把退役探针挡下来」这条既有行为：
// 历史行里可能还带着旧版本写进去的退役探针结论（identity / echo_rewrite /
// system_prompt / tokenizer……），而用户的详情弹窗会把 ModelAuditReport 原样渲染出来。
// 清洗只作用在**发出去的那一份**上：verdict/score/plain 与所有活着的条目一字不动，
// 既不清库也不重新评分——否则同一个结果点一次刷新就变一个样。

// retiredProbeReport 是一份「新旧混装」的历史报告：退役探针的结论行与仍然活着的探针
// 行混在同一组数组里，正是旧版本落库后的真实形态。
const retiredProbeReport = `{"verdict":"high","score":67,"disclaimer":"x",` +
	`"plain":{"headline":"看着像换过模型"},` +
	`"findings":[{"probe":"identity","score":15,"title":"家族不符"},{"probe":"token_delta","score":25,"title":"用量虚报"}],` +
	`"results":[{"probe_id":"echo_rewrite","ok":true},{"probe_id":"liveness","ok":true}],` +
	`"errors":[{"probe":"system_prompt","message":"refused"},{"probe":"token_delta","message":"timeout"}],` +
	`"highlights":[{"kind":"tokenizer","tone":"warn","text":"分词器不符"},{"kind":"fingerprint","tone":"ok","text":"最像 gpt-5"}]}`

// evictCachedLog 把一条日志挤出内存缓存，逼下次读取走数据库路径。
func evictCachedLog(t *testing.T, id int64) {
	t.Helper()
	relayLogCacheLock.Lock()
	kept := relayLogCache[:0]
	for _, item := range relayLogCache {
		if item.ID != id {
			kept = append(kept, item)
		}
	}
	relayLogCache = kept
	relayLogCacheLock.Unlock()
}

// assertRetiredProbesRedacted 是清洗结果的形状闸门：退役行全没了、活着的行一条不少，
// 并且 verdict/score/plain 原样保留（不重新评分）。
func assertRetiredProbesRedacted(t *testing.T, report string) {
	t.Helper()
	if strings.TrimSpace(report) == "" {
		t.Fatal("清洗后报告不能变空：旧报告里还有活着的条目要下发")
	}
	var view struct {
		Verdict string `json:"verdict"`
		Score   int    `json:"score"`
		Plain   struct {
			Headline string `json:"headline"`
		} `json:"plain"`
		Findings []struct {
			Probe string `json:"probe"`
		} `json:"findings"`
		Results []struct {
			ProbeID string `json:"probe_id"`
		} `json:"results"`
		Errors []struct {
			Probe string `json:"probe"`
		} `json:"errors"`
		Highlights []struct {
			Kind string `json:"kind"`
		} `json:"highlights"`
	}
	if err := json.Unmarshal([]byte(report), &view); err != nil {
		t.Fatalf("清洗后的报告必须是合法 JSON: %v\n%s", err, report)
	}

	// 不重新评分：结论与摘要必须是落库时的原值。
	if view.Verdict != "high" || view.Score != 67 || view.Plain.Headline != "看着像换过模型" {
		t.Fatalf("verdict/score/plain 被改写了（清洗不许重新评分）：verdict=%q score=%d headline=%q",
			view.Verdict, view.Score, view.Plain.Headline)
	}

	var findings, results, probeErrors, highlights []string
	for _, f := range view.Findings {
		findings = append(findings, f.Probe)
	}
	for _, r := range view.Results {
		results = append(results, r.ProbeID)
	}
	for _, e := range view.Errors {
		probeErrors = append(probeErrors, e.Probe)
	}
	for _, h := range view.Highlights {
		highlights = append(highlights, h.Kind)
	}
	if got := strings.Join(findings, ","); got != "token_delta" {
		t.Fatalf("风险项应只剩活着的 token_delta，实际 [%s]", got)
	}
	if got := strings.Join(results, ","); got != "liveness" {
		t.Fatalf("结果应只剩活着的 liveness，实际 [%s]", got)
	}
	if got := strings.Join(probeErrors, ","); got != "token_delta" {
		t.Fatalf("错误应只剩活着的 token_delta，实际 [%s]", got)
	}
	if got := strings.Join(highlights, ","); got != "fingerprint" {
		t.Fatalf("要点应只剩活着的 fingerprint，实际 [%s]", got)
	}

	// 词面再扫一遍：退役 id 不许以任何形式残留在下发文本里。
	for _, id := range []string{"identity", "echo_rewrite", "system_prompt", "tokenizer"} {
		if strings.Contains(report, `"`+id+`"`) {
			t.Fatalf("退役探针 %q 仍残留在下发的报告里：%s", id, report)
		}
	}
}

// assertStoredReportUnchanged 读详情不许回写库：库里那份原文必须一字未动。
func assertStoredReportUnchanged(t *testing.T, id int64, want string) {
	t.Helper()
	var row model.RelayLog
	if err := db.GetDB().WithContext(context.Background()).Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("重新读库: %v", err)
	}
	if row.ModelAuditReport != want {
		t.Fatalf("读详情改写了库里的报告（必须只改发出去的拷贝）\n got  %s\n want %s", row.ModelAuditReport, want)
	}
}

// assertCacheReportUnchanged 缓存里的原副本同样不许被改：下次读到的还是同一份原文。
func assertCacheReportUnchanged(t *testing.T, id int64, want string) {
	t.Helper()
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	for i := range relayLogCache {
		if relayLogCache[i].ID == id {
			if relayLogCache[i].ModelAuditReport != want {
				t.Fatalf("读详情改写了缓存里的报告副本\n got  %s\n want %s", relayLogCache[i].ModelAuditReport, want)
			}
			return
		}
	}
	t.Fatalf("缓存里找不到 id=%d 的那一行（用例前置不成立）", id)
}

// 缓存命中路径：详情弹窗拿到的是清洗过的报告，旧行里的退役行不再出现。
func TestDetailCachePathSanitizesRetiredProbes(t *testing.T) {
	id := seedCachedLogWith(t, 9_000_101, "high", 67, retiredProbeReport)

	got, err := RelayLogGetByID(context.Background(), id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	if got.ModelAuditReport == retiredProbeReport {
		t.Fatal("缓存路径没做退役清洗：旧报告的退役探针行被原样下发了")
	}
	assertRetiredProbesRedacted(t, got.ModelAuditReport)
	// 顶层的结论字段不参与清洗，必须原样。
	if got.ModelAuditVerdict != "high" || got.ModelAuditScore != 67 {
		t.Fatalf("结论字段被改动: verdict=%q score=%d", got.ModelAuditVerdict, got.ModelAuditScore)
	}
	assertStoredReportUnchanged(t, id, retiredProbeReport)
	assertCacheReportUnchanged(t, id, retiredProbeReport)
}

// 数据库路径：缓存被挤出后同样要清洗，同样不许回写。
func TestDetailDBPathSanitizesRetiredProbes(t *testing.T) {
	id := seedCachedLogWith(t, 9_000_102, "high", 67, retiredProbeReport)
	evictCachedLog(t, id)

	got, err := RelayLogGetByID(context.Background(), id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	if got.ModelAuditReport == retiredProbeReport {
		t.Fatal("数据库路径没做退役清洗：旧报告的退役探针行被原样下发了")
	}
	assertRetiredProbesRedacted(t, got.ModelAuditReport)
	assertStoredReportUnchanged(t, id, retiredProbeReport)
}

// 非 behavior 形态的报告（hlwy 对照）必须原样透传：它不在清洗范围内，重编码会丢掉
// 采样字段，也会让对照结论在界面上变样。
func TestDetailPathPassesThroughHlwyReport(t *testing.T) {
	const hlwy = `{"kind":"hlwy_compare","requested_model":"gpt-4o","verdict":"unknown","score":0,` +
		`"results":[{"probe_id":"identity"}],"findings":[],` +
		`"baseline_comparison":{"pairs":1,"sampled":120,"extra":{"keep":"me"}}}`
	id := seedCachedLogWith(t, 9_000_103, "unknown", 0, hlwy)

	got, err := RelayLogGetByID(context.Background(), id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	if got.ModelAuditReport != hlwy {
		t.Fatalf("hlwy 报告必须原样透传（含里面的 identity 行与采样字段）\n got  %s\n want %s",
			got.ModelAuditReport, hlwy)
	}
	assertStoredReportUnchanged(t, id, hlwy)
}

// 坏 JSON 不当坏报告重写：认不出形态就原样透传。
func TestDetailPathPassesThroughBadReportJSON(t *testing.T) {
	const bad = `{oops`
	id := seedCachedLogWith(t, 9_000_104, "high", 12, bad)

	got, err := RelayLogGetByID(context.Background(), id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	if got.ModelAuditReport != bad {
		t.Fatalf("坏 JSON 必须原样透传，实际 %q", got.ModelAuditReport)
	}
	assertStoredReportUnchanged(t, id, bad)
}

// 全是退役探针的旧报告：清洗后数组还在（是 [] 而不是 null），否则前端按数组渲染会炸。
func TestDetailPathKeepsEmptyArraysForFullyRetiredReport(t *testing.T) {
	const onlyRetired = `{"verdict":"medium","score":40,"disclaimer":"x",` +
		`"results":[{"probe_id":"identity","ok":true}],` +
		`"findings":[{"probe":"signature","score":40,"title":"x"}]}`
	id := seedCachedLogWith(t, 9_000_105, "medium", 40, onlyRetired)

	got, err := RelayLogGetByID(context.Background(), id, nil)
	if err != nil {
		t.Fatalf("RelayLogGetByID: %v", err)
	}
	var view map[string]json.RawMessage
	if err := json.Unmarshal([]byte(got.ModelAuditReport), &view); err != nil {
		t.Fatalf("清洗后的报告必须是合法 JSON: %v\n%s", err, got.ModelAuditReport)
	}
	for _, key := range []string{"results", "findings"} {
		if string(view[key]) != "[]" {
			t.Fatalf("%s 清洗后应是空数组，实际 %s（null 会让前端按数组渲染时出错）", key, view[key])
		}
	}
	if string(view["verdict"]) != `"medium"` || string(view["score"]) != `40` {
		t.Fatalf("结论被改写: verdict=%s score=%s", view["verdict"], view["score"])
	}
	assertStoredReportUnchanged(t, id, onlyRetired)
}
