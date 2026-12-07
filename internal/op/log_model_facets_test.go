package op

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// relayLogModelFacetFixture 是一组专挑边界的日志行:
//   - 9001 request==actual(同日志同名只能计一次, 但两侧来源都要标)
//   - 9002 request!=actual(两个值各自计数、各自来源)
//   - 9003 属于别的用户(普通用户绝不能看到)
//   - 9004 模型名前后带空格(必须 TRIM 后与 9001 合并成同一个值)
//   - 9005 在时间窗之外
//   - 9006/9007 LIKE 元字符 `_` 的字面量配对(gpt_4o 与 gptX4o 不能互相命中)
//   - 9008 唯一一个 google 家族模型(厂商级联用)
//   - 9009 别的用户 + 跨厂商(请求 claude-3、实际 gpt-4o), 行级 provider 筛选后仍会投影出两侧
//   - 9010 渠道检测探针(model_test 端点, hide_model_test 用)
//   - 9011 重试过(total_attempts=2 → warn 桶, retried 用)
func relayLogModelFacetFixture() []model.RelayLog {
	return []model.RelayLog{
		{ID: 9001, Time: 2000, UserID: 1, RequestModelName: "gpt-4o", ActualModelName: "gpt-4o", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9002, Time: 2001, UserID: 1, RequestModelName: "gpt-4o", ActualModelName: "gpt-4o-mini", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9003, Time: 2002, UserID: 2, RequestModelName: "claude-3", ActualModelName: "claude-3", RequestEndpoint: "messages", TotalAttempts: 1},
		{ID: 9004, Time: 2003, UserID: 1, RequestModelName: " gpt-4o ", ActualModelName: "gpt-4o", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9005, Time: 3000, UserID: 1, RequestModelName: "gpt-4o", ActualModelName: "gpt-4o", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9006, Time: 2004, UserID: 1, RequestModelName: "gpt_4o", ActualModelName: "gpt_4o", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9007, Time: 2005, UserID: 1, RequestModelName: "gptX4o", ActualModelName: "gptX4o", RequestEndpoint: "chat", TotalAttempts: 1},
		{ID: 9008, Time: 2006, UserID: 1, RequestModelName: "gemini-pro", ActualModelName: "gemini-pro", RequestEndpoint: "gemini", TotalAttempts: 1},
		{ID: 9009, Time: 2007, UserID: 2, RequestModelName: "claude-3", ActualModelName: "gpt-4o", RequestEndpoint: "messages", TotalAttempts: 2},
		{ID: 9010, Time: 2008, UserID: 1, RequestModelName: "probe-model", ActualModelName: "probe-model", RequestEndpoint: "model_test", TotalAttempts: 1},
		{ID: 9011, Time: 2009, UserID: 1, RequestModelName: "claude-3-haiku", ActualModelName: "claude-3-haiku", RequestEndpoint: "messages", TotalAttempts: 2},
	}
}

// relayLogModelFacetWindow 覆盖 9001~9011 中除 9005 之外的全部行。
func relayLogModelFacetWindow() (*int, *int) {
	start, end := 2000, 2100
	return &start, &end
}

// relayLogModelFacetKeys 把结果压成 "value|count|source+source" 便于逐项比对顺序。
func relayLogModelFacetKeys(items []RelayLogModelFacetItem) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, fmt.Sprintf("%s|%d|%s", item.Value, item.Count, strings.Join(item.Sources, "+")))
	}
	return keys
}

func relayLogModelFacetAssertKeys(t *testing.T, items []RelayLogModelFacetItem, want ...string) {
	t.Helper()
	got := relayLogModelFacetKeys(items)
	if strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Fatalf("facets = [%s]\nwant      [%s]", strings.Join(got, "; "), strings.Join(want, "; "))
	}
}

func relayLogModelFacetArgsContain(args []any, want string) bool {
	for _, arg := range args {
		if text, ok := arg.(string); ok && text == want {
			return true
		}
	}
	return false
}

func relayLogModelFacetSetPersistence(t *testing.T, enabled bool) {
	t.Helper()
	value := "false"
	if enabled {
		value = "true"
	}
	if err := SettingSetString(model.SettingKeyRelayLogKeepEnabled, value); err != nil {
		t.Fatalf("set persistence %v: %v", enabled, err)
	}
}

// relayLogModelFacetSeed 落库语料并重建搜索投影表(直接 Create 不走写入路径, 不重建会让
// scope.Search 在投影表上搜到空集 —— 那是测试自身的缺口)。
func relayLogModelFacetSeed(t *testing.T, ctx context.Context) []model.RelayLog {
	t.Helper()
	rows := relayLogModelFacetFixture()
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if err := relayLogSearchIndexRebuild(ctx); err != nil {
		t.Fatalf("rebuild search index: %v", err)
	}
	return rows
}

func relayLogModelFacetSeedCache(t *testing.T, rows []model.RelayLog) {
	t.Helper()
	relayLogCacheLock.Lock()
	relayLogCache = append([]model.RelayLog(nil), rows...)
	relayLogCacheLock.Unlock()
	t.Cleanup(func() {
		relayLogCacheLock.Lock()
		relayLogCache = make([]model.RelayLog, 0, relayLogMaxSize)
		relayLogPendingBytes = 0
		relayLogCacheLock.Unlock()
	})
}

// relayLogModelFacetSetupPersisted 准备一个"开了持久化 + 有语料"的库。
func relayLogModelFacetSetupPersisted(t *testing.T) context.Context {
	t.Helper()
	ctx := setupRelayLogTest(t)
	relayLogModelFacetSetPersistence(t, true)
	relayLogModelFacetSeed(t, ctx)
	return ctx
}

// 管理员全量: 同日志同名去重、跨名两侧计入、来源标注、排序(条数降序, 名字升序)。
func TestRelayLogModelFacetsAdminBaseline(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	result, err := RelayLogModelFacets(ctx, start, end, nil, "", 10, true)
	if err != nil {
		t.Fatalf("facets: %v", err)
	}
	if result.Source != "persisted" {
		t.Fatalf("source = %q, want persisted", result.Source)
	}
	if result.AsOf <= 0 {
		t.Fatalf("as_of = %d, want unix seconds", result.AsOf)
	}
	if result.HasMore {
		t.Fatalf("has_more = true with limit 10 over 8 values")
	}
	relayLogModelFacetAssertKeys(t, result.Items,
		"gpt-4o|4|request+actual", // 9001/9002/9004 请求 + 9001/9004/9009 实际 → 4 条日志
		"claude-3|2|request+actual",
		"claude-3-haiku|1|request+actual",
		"gemini-pro|1|request+actual",
		"gpt-4o-mini|1|actual", // 只当过实际模型
		"gptX4o|1|request+actual",
		"gpt_4o|1|request+actual",
		"probe-model|1|request+actual",
	)
}

func TestRelayLogModelFacetsTimeWindow(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)

	// 不给窗口 = 不限时间: 9005(窗外那行)也进来, gpt-4o 从 4 变 5。
	all, err := RelayLogModelFacets(ctx, nil, nil, nil, "", 1, true)
	if err != nil {
		t.Fatalf("facets without window: %v", err)
	}
	relayLogModelFacetAssertKeys(t, all.Items, "gpt-4o|5|request+actual")

	// 只给一端 = 同 RelayLogList, 不过滤。
	start, _ := relayLogModelFacetWindow()
	oneSided, err := RelayLogModelFacets(ctx, start, nil, nil, "", 1, true)
	if err != nil {
		t.Fatalf("facets one-sided window: %v", err)
	}
	relayLogModelFacetAssertKeys(t, oneSided.Items, "gpt-4o|5|request+actual")

	// 空窗口: 空数组(非 nil), 没有更多。
	emptyStart, emptyEnd := 1, 1
	empty, err := RelayLogModelFacets(ctx, &emptyStart, &emptyEnd, nil, "", 10, true)
	if err != nil {
		t.Fatalf("facets empty window: %v", err)
	}
	if empty.Items == nil || len(empty.Items) != 0 || empty.HasMore {
		t.Fatalf("empty window = %#v, want [] and has_more false", empty)
	}
}

// 已选中的模型不能把自己筛掉; 且查询不得改写调用方传进来的 scope。
func TestRelayLogModelFacetsModelScopeDoesNotSelfFilter(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	scope := &model.RelayLogScope{Model: "gemini-pro", Search: "chat"}
	before := *scope
	result, err := RelayLogModelFacets(ctx, start, end, scope, "", 10, true)
	if err != nil {
		t.Fatalf("facets: %v", err)
	}
	if *scope != before {
		t.Fatalf("caller scope mutated: %+v → %+v", before, *scope)
	}
	// scope.Model 被清空、scope.Search=chat 仍然生效(gemini 那行端点不是 chat, 所以不在)。
	relayLogModelFacetAssertKeys(t, result.Items,
		"gpt-4o|3|request+actual",
		"gpt-4o-mini|1|actual",
		"gptX4o|1|request+actual",
		"gpt_4o|1|request+actual",
	)
}

// 厂商级联: provider 是行级筛选, 管理员随后按两侧投影 —— 不一致的行可能带出别的厂商名。
func TestRelayLogModelFacetsProviderCascade(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	google, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Provider: "google"}, "", 10, true)
	if err != nil {
		t.Fatalf("facets google: %v", err)
	}
	relayLogModelFacetAssertKeys(t, google.Items, "gemini-pro|1|request+actual")

	openai, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Provider: "openai"}, "", 10, true)
	if err != nil {
		t.Fatalf("facets openai: %v", err)
	}
	// 9009 请求是 claude-3、实际是 gpt-4o: 行因实际模型命中 openai 而入选, 于是请求名也跟着出现。
	relayLogModelFacetAssertKeys(t, openai.Items,
		"gpt-4o|4|request+actual",
		"claude-3|1|request",
		"gpt-4o-mini|1|actual",
		"gptX4o|1|request+actual",
		"gpt_4o|1|request+actual",
	)

	unknown, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Provider: "unknown-provider-xyz"}, "", 10, true)
	if err != nil {
		t.Fatalf("facets unknown provider: %v", err)
	}
	if len(unknown.Items) != 0 {
		t.Fatalf("unknown provider must match nothing, got %v", relayLogModelFacetKeys(unknown.Items))
	}
}

// endpoint 家族 / model_test 探针 / retried / severity 全部继承。
func TestRelayLogModelFacetsInheritedFilters(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	gemini, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Endpoint: "gemini"}, "", 10, true)
	if err != nil {
		t.Fatalf("facets endpoint: %v", err)
	}
	relayLogModelFacetAssertKeys(t, gemini.Items, "gemini-pro|1|request+actual")

	hideTest, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{HideModelTest: true}, "", 10, true)
	if err != nil {
		t.Fatalf("facets hide model test: %v", err)
	}
	relayLogModelFacetAssertKeys(t, hideTest.Items,
		"gpt-4o|4|request+actual",
		"claude-3|2|request+actual",
		"claude-3-haiku|1|request+actual",
		"gemini-pro|1|request+actual",
		"gpt-4o-mini|1|actual",
		"gptX4o|1|request+actual",
		"gpt_4o|1|request+actual",
	)

	retried, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{RetriedOnly: true}, "", 10, true)
	if err != nil {
		t.Fatalf("facets retried: %v", err)
	}
	relayLogModelFacetAssertKeys(t, retried.Items,
		"claude-3|1|request",
		"claude-3-haiku|1|request+actual",
		"gpt-4o|1|actual",
	)

	warn, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Severity: "warn"}, "", 10, true)
	if err != nil {
		t.Fatalf("facets severity: %v", err)
	}
	relayLogModelFacetAssertKeys(t, warn.Items,
		"claude-3|1|request",
		"claude-3-haiku|1|request+actual",
		"gpt-4o|1|actual",
	)
}

// q 只筛候选值: 大小写不敏感、LIKE 元字符按字面匹配, 且绝不改写 scope.Search。
func TestRelayLogModelFacetsQOnlyNarrowsCandidates(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	scope := &model.RelayLogScope{Search: "chat"}
	before := *scope
	got, err := RelayLogModelFacets(ctx, start, end, scope, "  GPT-4  ", 10, true)
	if err != nil {
		t.Fatalf("facets q: %v", err)
	}
	if *scope != before {
		t.Fatalf("q 改写了调用方 scope: %+v → %+v", before, *scope)
	}
	relayLogModelFacetAssertKeys(t, got.Items,
		"gpt-4o|3|request+actual",
		"gpt-4o-mini|1|actual",
	)

	// 若 q 被写进 scope.Search, claude-3 那些行就会重新入选 —— 这里必须是空。
	probe, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{Search: "chat"}, "claude-3", 10, true)
	if err != nil {
		t.Fatalf("facets q probe: %v", err)
	}
	if len(probe.Items) != 0 {
		t.Fatalf("q 不该越过 scope.Search, got %v", relayLogModelFacetKeys(probe.Items))
	}

	// LIKE 元字符按字面: gpt_4o 不能命中 gptX4o。
	literal, err := RelayLogModelFacets(ctx, start, end, nil, "gpt_4o", 10, true)
	if err != nil {
		t.Fatalf("facets q literal: %v", err)
	}
	relayLogModelFacetAssertKeys(t, literal.Items, "gpt_4o|1|request+actual")
}

// 普通用户只 request: 实际模型、别人的日志都不能漏出来。
func TestRelayLogModelFacetsUserScopeHidesActualAndOthers(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	scope := &model.RelayLogScope{UserID: 1, Redact: true, UserProjection: true}
	result, err := RelayLogModelFacets(ctx, start, end, scope, "", 20, false)
	if err != nil {
		t.Fatalf("facets user: %v", err)
	}
	relayLogModelFacetAssertKeys(t, result.Items,
		"gpt-4o|3|request",
		"claude-3-haiku|1|request",
		"gemini-pro|1|request",
		"gptX4o|1|request",
		"gpt_4o|1|request",
		"probe-model|1|request",
	)
	for _, item := range result.Items {
		if strings.Join(item.Sources, "+") != "request" {
			t.Fatalf("%s 泄露了非 request 来源: %v", item.Value, item.Sources)
		}
		switch item.Value {
		case "gpt-4o-mini", "claude-3":
			t.Fatalf("普通用户看到了不该出现的模型 %q(实际模型或他人日志)", item.Value)
		}
	}

	// 管理员即使显式传了 Redact / UserProjection, 也不能拿到 actual(那条边界不开特例)。
	for _, deny := range []*model.RelayLogScope{{UserID: 1, Redact: true}, {UserID: 1, UserProjection: true}} {
		if relayLogModelFacetUsesActual(true, deny) {
			t.Fatalf("Redact/UserProjection 下不该允许 actual: %+v", *deny)
		}
		denied, err := RelayLogModelFacets(ctx, start, end, deny, "", 20, true)
		if err != nil {
			t.Fatalf("facets denied actual: %v", err)
		}
		for _, item := range denied.Items {
			if strings.Contains(strings.Join(item.Sources, "+"), "actual") {
				t.Fatalf("Redact/UserProjection 下仍标了 actual: %v", relayLogModelFacetKeys(denied.Items))
			}
			if item.Value == "gpt-4o-mini" {
				t.Fatalf("Redact/UserProjection 下泄露了实际模型: %v", relayLogModelFacetKeys(denied.Items))
			}
		}
	}
}

// 拿不到 actual 的调用方: 外部漏传 UserProjection(false) 时 op 必须自守 ——
// search / provider 只能看 request 侧, 否则 actual-only 的名字会从「筛选」和「计数」两侧漏出去。
func TestRelayLogModelFacetsNonActualScopeIsProjected(t *testing.T) {
	ctx := setupRelayLogTest(t)
	relayLogModelFacetSetPersistence(t, true)
	rows := relayLogModelFacetSeed(t, ctx)
	start, end := relayLogModelFacetWindow()

	for _, phase := range []struct {
		name   string
		memory bool
	}{{"persisted", false}, {"memory", true}} {
		t.Run(phase.name, func(t *testing.T) {
			relayLogModelFacetSetPersistence(t, !phase.memory)
			relayLogModelFacetSeedCache(t, rows)
			// ① actual-only 的搜索词: 9002 请求是 gpt-4o, 只有 actual 是 gpt-4o-mini。
			for _, admin := range []bool{false, true} {
				searchScope := &model.RelayLogScope{UserID: 1, Redact: true, Search: "gpt-4o-mini"}
				before := *searchScope
				found, err := RelayLogModelFacets(ctx, start, end, searchScope, "", 20, admin)
				if err != nil {
					t.Fatalf("search probe admin=%v: %v", admin, err)
				}
				if *searchScope != before {
					t.Fatalf("调用方 scope 被改写: %+v → %+v", before, *searchScope)
				}
				if len(found.Items) != 0 {
					t.Fatalf("actual-only 搜索词 admin=%v 不该命中: %v", admin, relayLogModelFacetKeys(found.Items))
				}
			}
			// ② provider 也不能靠 actual 命中: 9009(用户 2) 请求 claude-3、实际 gpt-4o。
			nonAdminScope := &model.RelayLogScope{UserID: 2, Provider: "openai"}
			before := *nonAdminScope
			none, err := RelayLogModelFacets(ctx, start, end, nonAdminScope, "", 20, false)
			if err != nil {
				t.Fatalf("provider probe: %v", err)
			}
			if *nonAdminScope != before {
				t.Fatalf("调用方 scope 被改写: %+v → %+v", before, *nonAdminScope)
			}
			if len(none.Items) != 0 {
				t.Fatalf("actual 不该参与 provider 筛选: %v", relayLogModelFacetKeys(none.Items))
			}
			// 对照: 同一 scope 下管理员能看到 9009 的两侧 —— 证明上面的空结果不是探针失灵。
			adminItems, err := RelayLogModelFacets(ctx, start, end, &model.RelayLogScope{UserID: 2, Provider: "openai"}, "", 20, true)
			if err != nil {
				t.Fatalf("provider contrast: %v", err)
			}
			relayLogModelFacetAssertKeys(t, adminItems.Items, "claude-3|1|request", "gpt-4o|1|actual")
		})
	}
}

func TestRelayLogModelFacetsLimitAndHasMore(t *testing.T) {
	ctx := relayLogModelFacetSetupPersisted(t)
	start, end := relayLogModelFacetWindow()

	page, err := RelayLogModelFacets(ctx, start, end, nil, "", 2, true)
	if err != nil {
		t.Fatalf("facets limit 2: %v", err)
	}
	if len(page.Items) != 2 || !page.HasMore {
		t.Fatalf("limit=2 → %d items has_more=%v, want 2/true", len(page.Items), page.HasMore)
	}
	relayLogModelFacetAssertKeys(t, page.Items, "gpt-4o|4|request+actual", "claude-3|2|request+actual")

	negative, err := RelayLogModelFacets(ctx, start, end, nil, "", -3, true)
	if err != nil {
		t.Fatalf("facets limit -3: %v", err)
	}
	if len(negative.Items) != 1 || !negative.HasMore {
		t.Fatalf("limit=-3 → %d items has_more=%v, want 1/true", len(negative.Items), negative.HasMore)
	}

	// limit=0 是"没给" → 默认 50: 8 个值全给, 没有更多。
	zero, err := RelayLogModelFacets(ctx, start, end, nil, "", 0, true)
	if err != nil {
		t.Fatalf("facets limit 0: %v", err)
	}
	if len(zero.Items) != 8 || zero.HasMore {
		t.Fatalf("limit=0 → %d items has_more=%v, want 8/false", len(zero.Items), zero.HasMore)
	}

	big, err := RelayLogModelFacets(ctx, start, end, nil, "", 500, true)
	if err != nil {
		t.Fatalf("facets limit 500: %v", err)
	}
	if len(big.Items) != 8 || big.HasMore {
		t.Fatalf("limit=500 → %d items has_more=%v, want 8/false", len(big.Items), big.HasMore)
	}
}

func TestRelayLogModelFacetLimitClamp(t *testing.T) {
	for _, tc := range []struct{ in, want int }{
		{0, RelayLogModelFacetsDefaultLimit},
		{-1, 1},
		{-200, 1},
		{1, 1},
		{50, 50},
		{200, RelayLogModelFacetsMaxLimit},
		{201, RelayLogModelFacetsMaxLimit},
		{100000, RelayLogModelFacetsMaxLimit},
	} {
		if got := relayLogModelFacetLimit(tc.in); got != tc.want {
			t.Fatalf("limit %d → %d, want %d", tc.in, got, tc.want)
		}
	}
	if relayLogModelFacetScope(nil) != nil {
		t.Fatal("nil scope must stay nil")
	}
}

func TestRelayLogModelFacetUsesActual(t *testing.T) {
	for _, tc := range []struct {
		name  string
		admin bool
		scope *model.RelayLogScope
		want  bool
	}{
		{"admin", true, nil, true},
		{"admin empty scope", true, &model.RelayLogScope{}, true},
		{"admin redacted", true, &model.RelayLogScope{Redact: true}, false},
		{"admin user projection", true, &model.RelayLogScope{UserProjection: true}, false},
		{"user", false, nil, false},
		{"user with scope", false, &model.RelayLogScope{UserID: 3}, false},
	} {
		if got := relayLogModelFacetUsesActual(tc.admin, tc.scope); got != tc.want {
			t.Fatalf("%s: uses_actual = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// 内存模式(未开持久化)与落库路径必须同语义: 同一批行、同一 scope 下逐项相同的候选值。
// Source 本来就不同, 只比 Items / HasMore。
func TestRelayLogModelFacetsMemoryMatchesPersisted(t *testing.T) {
	ctx := setupRelayLogTest(t)
	relayLogModelFacetSetPersistence(t, true)
	rows := relayLogModelFacetSeed(t, ctx)
	start, end := relayLogModelFacetWindow()

	cases := []struct {
		name  string
		scope *model.RelayLogScope
		q     string
		limit int
		admin bool
	}{
		{"无过滤", nil, "", 20, true},
		{"scope.Search", &model.RelayLogScope{Search: "chat"}, "", 20, true},
		{"scope.Provider", &model.RelayLogScope{Provider: "openai"}, "", 20, true},
		{"scope.Model不自筛", &model.RelayLogScope{Model: "gemini-pro"}, "", 20, true},
		{"q只筛候选", nil, "gpt-4", 20, true},
		{"limit=2有更多", nil, "", 2, true},
		{"limit<0夹到1", nil, "", -3, true},
		{"limit=0默认50", nil, "", 0, true},
		{"普通用户scope", &model.RelayLogScope{UserID: 1, Redact: true, UserProjection: true}, "", 20, false},
		{"空结果", &model.RelayLogScope{Search: "no-such-token-xyz"}, "", 20, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			relayLogModelFacetSetPersistence(t, true)
			persisted, err := RelayLogModelFacets(ctx, start, end, tc.scope, tc.q, tc.limit, tc.admin)
			if err != nil {
				t.Fatalf("persisted: %v", err)
			}
			relayLogModelFacetSetPersistence(t, false)
			relayLogModelFacetSeedCache(t, rows)
			memory, err := RelayLogModelFacets(ctx, start, end, tc.scope, tc.q, tc.limit, tc.admin)
			if err != nil {
				t.Fatalf("memory: %v", err)
			}
			if persisted.Source != "persisted" || memory.Source != "memory" {
				t.Fatalf("source persisted=%q memory=%q", persisted.Source, memory.Source)
			}
			if persisted.Items == nil || memory.Items == nil {
				t.Fatalf("Items 不能是 nil: persisted=%#v memory=%#v", persisted.Items, memory.Items)
			}
			if persisted.HasMore != memory.HasMore {
				t.Fatalf("has_more persisted=%v memory=%v", persisted.HasMore, memory.HasMore)
			}
			want, got := relayLogModelFacetKeys(persisted.Items), relayLogModelFacetKeys(memory.Items)
			if strings.Join(want, "; ") != strings.Join(got, "; ") {
				t.Fatalf("两路径不一致:\npersisted [%s]\nmemory    [%s]", strings.Join(want, "; "), strings.Join(got, "; "))
			}
			if tc.name == "空结果" && (len(persisted.Items) != 0 || len(memory.Items) != 0 || persisted.HasMore || memory.HasMore) {
				t.Fatalf("空结果应为 []/has_more=false: %#v %#v", persisted, memory)
			}
		})
	}

	// 未开持久化就只读缓存: 缓存清空后即便 DB 里还有行, 也必须返回空(证明没回退去读 DB)。
	relayLogModelFacetSetPersistence(t, false)
	relayLogModelFacetSeedCache(t, nil)
	empty, err := RelayLogModelFacets(ctx, start, end, nil, "", 20, true)
	if err != nil {
		t.Fatalf("memory empty facets: %v", err)
	}
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("memory empty = %#v, want []", empty)
	}
}

// 聚合外层 SQL 的形状: UNION ALL / 按 id 去重 / 来源位 / 排序口径 / 方言安全的字面量。
func TestRelayLogModelFacetUnionSQLShape(t *testing.T) {
	both := relayLogModelFacetUnionSQL([]string{"A", "B"})
	for _, want := range []string{
		"COUNT(DISTINCT m.id) AS cnt",
		"MAX(m.from_req) AS from_req",
		"MAX(m.from_act) AS from_act",
		"GROUP BY TRIM(m.facet_value)",
		"ORDER BY cnt DESC, TRIM(m.facet_value) ASC",
		"WHERE TRIM(m.facet_value) <> ''",
		"UNION ALL",
		"LIMIT ?",
	} {
		if !strings.Contains(both, want) {
			t.Fatalf("union SQL 缺 %q:\n%s", want, both)
		}
	}
	if strings.Contains(both, "LOWER(") {
		t.Fatalf("排序不该折叠大小写:\n%s", both)
	}
	if strings.Contains(both, `\`) {
		t.Fatalf("本文件的 SQL 不该出现反斜杠字面量:\n%s", both)
	}
	if got := strings.Count(both, "?"); got != 1 {
		t.Fatalf("占位符 = %d, want 1(只有 LIMIT)\n%s", got, both)
	}

	single := relayLogModelFacetUnionSQL([]string{"A"})
	if strings.Contains(single, "UNION ALL") || !strings.Contains(single, "src_req") || strings.Contains(single, "src_act") {
		t.Fatalf("单分支(普通用户)只该有 request 分支:\n%s", single)
	}

	qCond := relayLogModelFacetQCond("request_model_name")
	if !strings.Contains(qCond, "LIKE ? ESCAPE '!'") || strings.Contains(qCond, `\`) {
		t.Fatalf("q 谓词必须用三库通用的 ESCAPE '!' 字面量: %s", qCond)
	}
}

// 窄投影 + 过滤条件完全复用 relayLogApplyScope(与参考查询的 WHERE 逐字相同)。
func TestRelayLogModelFacetBaseNarrowProjectionAndScopeReuse(t *testing.T) {
	ctx := setupRelayLogTest(t)
	start, end := 2000, 2100
	yes := true
	scope := &model.RelayLogScope{
		UserID: 1, Endpoint: "chat", Provider: "openai", Severity: "error",
		RetriedOnly: true, HideModelTest: true, Search: "gpt", UpstreamModelMismatch: &yes,
	}
	scoped := relayLogModelFacetScope(scope)
	if scoped.Model != "" || scoped.Search != "gpt" || scoped.UserID != 1 || !scoped.HideModelTest {
		t.Fatalf("scope 复制不对: %+v", *scoped)
	}

	captured := func(query *gorm.DB) string {
		t.Helper()
		return query.Session(&gorm.Session{DryRun: true}).Find(&[]model.RelayLog{}).Statement.SQL.String()
	}
	facetSQL := captured(relayLogModelFacetBase(ctx, db.GetDB(), &start, &end, scoped))
	// 窄投影: SELECT 与 FROM 之间必须恰好是这三列, 不得回退成整行/正文。
	const selectPrefix = "SELECT "
	fromIdx := strings.Index(facetSQL, " FROM ")
	if fromIdx < len(selectPrefix) || facetSQL[len(selectPrefix):fromIdx] != relayLogModelFacetCols {
		t.Fatalf("窄投影列不对(应恰好是 %q):\n%s", relayLogModelFacetCols, facetSQL)
	}
	for _, forbidden := range []string{"request_content", "response_content", "upstream_request_body", "model_audit_report", "debug_info"} {
		if strings.Contains(facetSQL, forbidden) {
			t.Fatalf("子查询里出现了不该取的列 %q:\n%s", forbidden, facetSQL)
		}
	}

	reference := db.GetDB().WithContext(ctx).Model(&model.RelayLog{})
	reference = reference.Where("time >= ? AND time <= ?", start, end)
	reference = relayLogApplyScope(reference, scoped)
	referenceSQL := captured(reference)
	marker := strings.Index(referenceSQL, " WHERE ")
	if marker < 0 {
		t.Fatalf("参考查询没有 WHERE:\n%s", referenceSQL)
	}
	if !strings.HasSuffix(facetSQL, referenceSQL[marker:]) {
		t.Fatalf("facets 没有逐字复用 relayLogApplyScope:\nfacet %s\nref   %s", facetSQL, referenceSQL[marker:])
	}
	for _, want := range []string{"user_id = ?", "request_endpoint", "severity = ?", "total_attempts > 1", "upstream_model_mismatch"} {
		if !strings.Contains(facetSQL, want) {
			t.Fatalf("继承的过滤条件缺 %q:\n%s", want, facetSQL)
		}
	}
}

// MySQL: 子查询取参数化 SQL + Vars(DryRun, 不执行), 只把 ESCAPE '\' 换成 CHAR(92);
// 占位符个数必须与 args 完全对齐(证明是"参数 + 文本替换", 不是插值)。
func TestRelayLogModelFacetQueryMySQLRewritesEscapeLiteral(t *testing.T) {
	conn, err := gorm.Open(
		mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/facets", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.Discard},
	)
	if err != nil {
		t.Fatalf("open mysql dry-run: %v", err)
	}
	start, end := 10, 20
	scope := &model.RelayLogScope{UserID: 7, Endpoint: "chat", Provider: "openai", HideModelTest: true}
	query, args, err := relayLogModelFacetQuery(context.Background(), conn, &start, &end, scope, "gpt_4o", 5, true)
	if err != nil {
		t.Fatalf("build mysql facets query: %v", err)
	}
	if strings.Contains(query, relayLogModelFacetMySQLEscapeLiteral) {
		t.Fatalf("MySQL 仍留着 ESCAPE '\\' 字面量(默认 sql_mode 下是语法错):\n%s", query)
	}
	// 正向断言: 替换真的发生了(若 shared filter 将来改用别的 escape 字面量, 本行随之更新)。
	if !strings.Contains(query, relayLogModelFacetMySQLEscapeExpr) {
		t.Fatalf("MySQL 没换成 ESCAPE CHAR(92):\n%s", query)
	}
	if !strings.Contains(query, "ESCAPE '!'") {
		t.Fatalf("q 谓词丢了 ESCAPE '!':\n%s", query)
	}
	if !strings.Contains(query, "`relay_logs`") || !strings.Contains(query, "COUNT(DISTINCT m.id)") {
		t.Fatalf("MySQL 文本里没有方言引号/聚合:\n%s", query)
	}
	if strings.Count(query, "UNION ALL") != 1 || strings.Count(query, "src_req") != 1 || strings.Count(query, "src_act") != 1 {
		t.Fatalf("分支形状不对:\n%s", query)
	}
	if got, want := strings.Count(query, "?"), len(args); got != want {
		t.Fatalf("占位符 %d 个, args %d 个(应逐一对齐):\n%s", got, want, query)
	}
	// 没有插值: 绑定参数(模型名 pattern / 用户 id)不能出现在 SQL 文本里。
	for _, leaked := range []string{"gpt", "2000", "user_id = 7"} {
		if strings.Contains(query, leaked) {
			t.Fatalf("参数被插值进 SQL 文本(%q):\n%s", leaked, query)
		}
	}
	if last, ok := args[len(args)-1].(int); !ok || last != 6 {
		t.Fatalf("最后一个 arg 应是 limit+1=6, got %#v", args[len(args)-1])
	}
}

// PostgreSQL: 仍把 *gorm.DB 子查询交给 GORM。这里真正把外层 Raw 展开成完整 SQL(不 Scan,
// DryRun 下 Scan 会返回 ErrDryRunModeUnsupported), 核对两个子查询、$n 占位与 Vars 顺序。
func TestRelayLogModelFacetQueryPostgresExpandsGormSubqueries(t *testing.T) {
	conn, err := gorm.Open(
		postgres.New(postgres.Config{DSN: "host=127.0.0.1 port=1 user=u dbname=facets sslmode=disable"}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.Discard},
	)
	if err != nil {
		t.Fatalf("open postgres dry-run: %v", err)
	}
	start, end := 10, 20
	scope := &model.RelayLogScope{UserID: 7, Endpoint: "chat"}
	query, args, err := relayLogModelFacetQuery(context.Background(), conn, &start, &end, scope, "gpt_4o", 5, true)
	if err != nil {
		t.Fatalf("build postgres facets query: %v", err)
	}
	if len(args) != 3 {
		t.Fatalf("postgres 应有两个子查询 + limit 三个 args, got %d", len(args))
	}
	for i := 0; i < 2; i++ {
		if _, ok := args[i].(*gorm.DB); !ok {
			t.Fatalf("args[%d] 应是 *gorm.DB 子查询, got %T", i, args[i])
		}
	}
	raw := conn.WithContext(context.Background()).Raw(query, args...)
	sql := raw.Statement.SQL.String()
	for _, want := range []string{"UNION ALL", "src_req", "src_act", "COUNT(DISTINCT m.id)", "LIMIT $13"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("展开后的 SQL 缺 %q:\n%s", want, sql)
		}
	}
	if got := strings.Count(sql, `"relay_logs"`); got != 2 {
		t.Fatalf("两个子查询都该在完整 SQL 里(relay_logs 出现 %d 次):\n%s", got, sql)
	}
	if strings.Contains(sql, "?") || strings.Count(sql, "$") != 13 {
		t.Fatalf("占位符应逐个变成 $1..$13 且不重不漏:\n%s", sql)
	}
	if strings.Contains(sql, "ESCAPE CHAR(92)") {
		t.Fatalf("MySQL 专用的 ESCAPE 替换泄到了 postgres:\n%s", sql)
	}
	// 两个分支各一组 (time, user_id, endpoint 精确+家族, q), 最后是 limit+1。
	wantVars := []any{10, 20, 7, "chat", `chat\_%`, "%gpt!_4o%", 10, 20, 7, "chat", `chat\_%`, "%gpt!_4o%", 6}
	if len(raw.Statement.Vars) != len(wantVars) {
		t.Fatalf("Vars 个数 %d, want %d: %#v", len(raw.Statement.Vars), len(wantVars), raw.Statement.Vars)
	}
	for i, want := range wantVars {
		if raw.Statement.Vars[i] != want {
			t.Fatalf("Vars[%d] = %#v, want %#v", i, raw.Statement.Vars[i], want)
		}
	}
}

// MySQL: scope.Search 也走完整复用(需真实库让 relayLogApplySearch 探测投影表), 绑定仍逐一对齐;
// q 里的 % / ! / _ 只以转义后的绑定参数出现, 绝不进 SQL 文本。
func TestRelayLogModelFacetQueryMySQLInheritsSearch(t *testing.T) {
	ctx := setupRelayLogTest(t) // 只为 relayLogApplySearch 的投影表探测提供真实 DB
	conn, err := gorm.Open(
		mysql.New(mysql.Config{DSN: "u:p@tcp(127.0.0.1:1)/facets", SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.Discard},
	)
	if err != nil {
		t.Fatalf("open mysql dry-run: %v", err)
	}
	start, end := 10, 20
	plain, plainArgs, err := relayLogModelFacetQuery(ctx, conn, &start, &end, &model.RelayLogScope{UserID: 7, UserProjection: true}, "", 5, false)
	if err != nil {
		t.Fatalf("build plain mysql query: %v", err)
	}
	if strings.Contains(plain, "request_endpoint") {
		t.Fatalf("无 search/endpoint 时不该出现搜索设计列:\n%s", plain)
	}
	const q = "100%_done!"
	searched := &model.RelayLogScope{UserID: 7, UserProjection: true, Search: "boom"}
	query, args, err := relayLogModelFacetQuery(ctx, conn, &start, &end, searched, q, 5, false)
	if err != nil {
		t.Fatalf("build searched mysql query: %v", err)
	}
	if !strings.Contains(query, "request_endpoint") {
		t.Fatalf("scope.Search 没被复用进 SQL:\n%s", query)
	}
	if len(args) <= len(plainArgs) {
		t.Fatalf("scope.Search + q 应带来更多绑定参数: %d -> %d", len(plainArgs), len(args))
	}
	if strings.Contains(query, relayLogModelFacetMySQLEscapeLiteral) || !strings.Contains(query, relayLogModelFacetMySQLEscapeExpr) {
		t.Fatalf("MySQL 的 ESCAPE 字面量替换不对:\n%s", query)
	}
	if !strings.Contains(query, "ESCAPE '!'") {
		t.Fatalf("q 谓词丢了 ESCAPE '!':\n%s", query)
	}
	if got, want := strings.Count(query, "?"), len(args); got != want {
		t.Fatalf("占位符 %d 个, args %d 个:\n%s", got, want, query)
	}
	pattern := mediaTaskModelLikePattern(strings.ToLower(strings.TrimSpace(q)))
	if !relayLogModelFacetArgsContain(args, pattern) {
		t.Fatalf("转义后的 q pattern %q 不在绑定参数里: %#v", pattern, args)
	}
	if strings.Contains(query, "100%") || strings.Contains(query, pattern) {
		t.Fatalf("q 被插值进 SQL 文本:\n%s", query)
	}
}
