package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/router"
)

// 这三个用例只测 handler 这一层：limit 归一化、参数校验、角色范围、真实路由解析。聚合口径
// （怎么数、怎么挑候选）归 op 自己的测试，这里不重复。
//
// 夹具直接写库、不走 relay 落库开关，和 log_user_projection_test.go 同一套路。搜索投影
// 行必须补：测试库初始化时 relay_logs 还是空的，迁移 014 会把投影表记成"已补齐"，之后
// op 的搜索只查投影表（op/log_search_query.go 的 complete 分支），不补行就永远搜不到。

// TestLogModelFacetLimit 直接对着 context 断言归一化结果，不经过路由与 DB：
// 期望值是字面量，任何夹紧边界改动都会在这里变红。
func TestLogModelFacetLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		query string
		want  int
	}{
		{"absent", "", 50},
		{"empty", "?limit=", 50},
		{"garbage", "?limit=abc", 50},
		{"zero", "?limit=0", 1},
		{"negative", "?limit=-5", 1},
		{"one", "?limit=1", 1},
		{"padded", "?limit=%207%20", 7},
		{"max", "?limit=200", 200},
		{"over max", "?limit=201", 200},
		{"way over max", "?limit=1000", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/log/model-facets"+tc.query, nil)
			if got := logModelFacetLimit(c); got != tc.want {
				t.Fatalf("%q: limit=%d want %d", tc.query, got, tc.want)
			}
		})
	}
}

func TestLogModelFacetsFilterInheritance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	user, err := op.UserCreate(model.UserCreateRequest{Username: "facet-user", Password: "temporary-password", Role: model.UserRoleUser, Status: model.UserStatusActive}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := op.UserCreate(model.UserCreateRequest{Username: "facet-other", Password: "temporary-password", Role: model.UserRoleUser, Status: model.UserStatusActive}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("reset temporary test logs: %v", err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	base := time.Now().Unix()
	yes, no := true, false
	// 四行的组合是刻意挑的，别随手改：
	//   - alpha-one 有 actual 名（验证 actual 候选与普通用户隐藏）；
	//   - gpt-alpha-two 是 openai 分类样本、error+attempts=2（error 与 retried 不冲突），
	//     也是"完整参数"组合的唯一命中；
	//   - beta-other 属于另一个用户（验证范围收窄与越权防御）；
	//   - gamma-probe 是 model_test 端点样本（验证 hide_model_test）。
	rows := []model.RelayLog{
		{ID: 4101, Time: base, UserID: user.ID, APIKeyID: 4101, UserName: user.Username, RequestModelName: "alpha-one", ActualModelName: "alpha-one-actual", RequestEndpoint: "/v1/chat/completions", Severity: model.RelayLogSeveritySuccess, TotalAttempts: 1},
		{ID: 4102, Time: base, UserID: user.ID, APIKeyID: 4102, UserName: user.Username, RequestModelName: "gpt-alpha-two", RequestEndpoint: "/v1/messages", Severity: model.RelayLogSeverityError, Error: "upstream rejected", TotalAttempts: 2, UpstreamModelMismatch: &yes},
		{ID: 4103, Time: base, UserID: other.ID, APIKeyID: 4103, UserName: other.Username, RequestModelName: "beta-other", RequestEndpoint: "/v1/chat/completions", Severity: model.RelayLogSeveritySuccess, TotalAttempts: 1, UpstreamModelMismatch: &no},
		{ID: 4104, Time: base, UserID: user.ID, APIKeyID: 4101, UserName: user.Username, RequestModelName: "gamma-probe", RequestEndpoint: "model_test_channel", Severity: model.RelayLogSeverityError, Error: "probe failed", TotalAttempts: 1},
	}
	for _, row := range rows {
		if err := db.GetDB().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		index := model.RelayLogSearchIndex{ID: row.ID, UserName: row.UserName, RequestAPIKeyName: row.RequestAPIKeyName, RequestModelName: row.RequestModelName, ActualModelName: row.ActualModelName, RequestEndpoint: row.RequestEndpoint}
		if err := db.GetDB().Create(&index).Error; err != nil {
			t.Fatal(err)
		}
	}

	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatal(err)
	}
	const facetPath = "/api/v1/log/model-facets"

	type facetItem struct {
		Value   string   `json:"value"`
		Count   int64    `json:"count"`
		Sources []string `json:"sources"`
	}
	type facetData struct {
		Items   []facetItem `json:"items"`
		HasMore bool        `json:"has_more"`
		AsOf    int64       `json:"as_of"`
		Source  string      `json:"source"`
	}

	call := func(query, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, facetPath+query, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s status=%d want=%d body=%s", query, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	read := func(rec *httptest.ResponseRecorder) facetData {
		t.Helper()
		var envelope struct {
			Data facetData `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode: %v body=%s", err, rec.Body.String())
		}
		for _, item := range envelope.Data.Items {
			if item.Count < 1 {
				t.Fatalf("item=%+v must carry a positive count", item)
			}
		}
		return envelope.Data
	}
	facets := func(query string) facetData {
		t.Helper()
		return read(call(query, settingAuthAdminToken, http.StatusOK))
	}
	values := func(data facetData) []string {
		out := make([]string, 0, len(data.Items))
		for _, item := range data.Items {
			out = append(out, item.Value)
		}
		slices.Sort(out)
		return out
	}
	itemOf := func(data facetData, value string) facetItem {
		t.Helper()
		for _, item := range data.Items {
			if item.Value == value {
				return item
			}
		}
		t.Fatalf("candidate %q missing from %v", value, values(data))
		return facetItem{}
	}

	// 管理员无过滤：五个候选（4 个请求名 + 1 个 actual 名）逐个点名，顺序无关。
	all := facets("?start_time=" + strconv.FormatInt(base-60, 10) + "&end_time=" + strconv.FormatInt(base+60, 10))
	if all.Source != "persisted" {
		t.Fatalf("source=%q want persisted (body must name where the numbers came from)", all.Source)
	}
	if now := time.Now().Unix(); all.AsOf < now-300 || all.AsOf > now+300 {
		t.Fatalf("as_of=%d is not a plausible observation time (now=%d)", all.AsOf, now)
	}
	if got, want := values(all), []string{"alpha-one", "alpha-one-actual", "beta-other", "gamma-probe", "gpt-alpha-two"}; !slices.Equal(got, want) {
		t.Fatalf("admin candidates=%v want %v", got, want)
	}
	if got := itemOf(all, "alpha-one"); got.Count != 1 || !slices.Contains(got.Sources, "request") {
		t.Fatalf("alpha-one item=%+v want count 1 and a request source", got)
	}
	if got := itemOf(all, "alpha-one-actual"); !slices.Contains(got.Sources, "actual") {
		t.Fatalf("admin must see the actual-only candidate with an actual source, item=%+v", got)
	}
	if all.HasMore {
		t.Fatal("five candidates fit the default limit, has_more must be false")
	}

	// 时间窗口没有行时必须给空数组而不是 null，且 has_more=false。
	empty := facets("?start_time=" + strconv.FormatInt(base+3600, 10) + "&end_time=" + strconv.FormatInt(base+3660, 10))
	if empty.Items == nil {
		t.Fatal("empty candidate list must serialize as [] not null")
	}
	if len(empty.Items) != 0 || empty.HasMore {
		t.Fatalf("window without rows must be empty, got %v has_more=%v", values(empty), empty.HasMore)
	}

	// 管理员范围参数：user_id / api_key_id / endpoint 各自命中精确候选集。
	if byUser := facets("?user_id=" + strconv.Itoa(other.ID)); !slices.Equal(values(byUser), []string{"beta-other"}) {
		t.Fatalf("user_id filter not inherited: %v", values(byUser))
	} else if got := itemOf(byUser, "beta-other"); got.Count != 1 || !slices.Contains(got.Sources, "request") {
		t.Fatalf("beta-other item=%+v want count 1 and a request source", got)
	}
	if byKey := facets("?api_key_id=4101"); !slices.Equal(values(byKey), []string{"alpha-one", "alpha-one-actual", "gamma-probe"}) {
		t.Fatalf("api_key_id filter not inherited: %v", values(byKey))
	}
	if byEndpoint := facets("?endpoint=/v1/messages"); !slices.Equal(values(byEndpoint), []string{"gpt-alpha-two"}) {
		t.Fatalf("endpoint filter not inherited: %v", values(byEndpoint))
	}

	// provider 在 handler 层单独验：已知分类命中、别的分类空、未知提供商空。
	if byProvider := facets("?provider=openai"); !slices.Equal(values(byProvider), []string{"gpt-alpha-two"}) {
		t.Fatalf("provider=openai must hit exactly the gpt sample: %v", values(byProvider))
	}
	if byProvider := facets("?provider=anthropic"); len(byProvider.Items) != 0 || byProvider.HasMore {
		t.Fatalf("provider=anthropic has no sample here and must be empty: %v", values(byProvider))
	}
	if byProvider := facets("?provider=not-a-provider"); len(byProvider.Items) != 0 {
		t.Fatalf("unknown provider must match nothing: %v", values(byProvider))
	}

	// 行级过滤：severity / retried / hide_model_test / upstream_model_mismatch / search。
	if bySeverity := facets("?severity=success"); !slices.Equal(values(bySeverity), []string{"alpha-one", "alpha-one-actual", "beta-other"}) {
		t.Fatalf("severity filter not inherited: %v", values(bySeverity))
	}
	if byRetried := facets("?retried=1"); !slices.Equal(values(byRetried), []string{"gpt-alpha-two"}) {
		t.Fatalf("retried filter not inherited: %v", values(byRetried))
	}
	if byHide := facets("?hide_model_test=1"); !slices.Equal(values(byHide), []string{"alpha-one", "alpha-one-actual", "beta-other", "gpt-alpha-two"}) {
		t.Fatalf("hide_model_test filter not inherited: %v", values(byHide))
	}
	if byMismatch := facets("?upstream_model_mismatch=1"); !slices.Equal(values(byMismatch), []string{"gpt-alpha-two"}) {
		t.Fatalf("mismatch=true filter not inherited: %v", values(byMismatch))
	}
	if byMatched := facets("?upstream_model_mismatch=0"); !slices.Equal(values(byMatched), []string{"beta-other"}) {
		t.Fatalf("mismatch=false filter not inherited: %v", values(byMatched))
	}
	if bySearch := facets("?search=beta-other"); !slices.Equal(values(bySearch), []string{"beta-other"}) {
		t.Fatalf("search filter not inherited: %v", values(bySearch))
	}

	// ?q= 只收窄候选名，且前后空白被剥掉；它绝不写进 scope.Search。
	for _, query := range []string{"?q=alpha", "?q=%20alpha%20"} {
		data := facets(query)
		if got, want := values(data), []string{"alpha-one", "alpha-one-actual", "gpt-alpha-two"}; !slices.Equal(got, want) {
			t.Fatalf("%s candidates=%v want %v", query, got, want)
		}
		for _, item := range data.Items {
			if !strings.Contains(strings.ToLower(item.Value), "alpha") {
				t.Fatalf("%s returned a non-matching candidate %q", query, item.Value)
			}
		}
	}
	if byQ := facets("?q=beta"); !slices.Equal(values(byQ), []string{"beta-other"}) {
		t.Fatalf("q=beta candidates: %v", values(byQ))
	}
	if composed := facets("?search=beta-other&q=alpha"); len(composed.Items) != 0 {
		t.Fatalf("q and search must compose, got %v", values(composed))
	}

	// ?model= 必须被清空：否则下拉框只剩当前选中的那个模型。
	if byModel := facets("?q=alpha&model=does-not-exist"); !slices.Equal(values(byModel), []string{"alpha-one", "alpha-one-actual", "gpt-alpha-two"}) {
		t.Fatalf("model filter must not self-filter the candidate list: %v", values(byModel))
	}

	// limit 端到端：1 项截断要报 has_more，200/非法文本要拿到完整五项且不报 has_more。
	for _, query := range []string{"?limit=1", "?limit=0", "?limit=-5"} {
		data := facets(query)
		if len(data.Items) != 1 || !data.HasMore {
			t.Fatalf("%s must clamp to one item and report has_more, got %v has_more=%v", query, values(data), data.HasMore)
		}
	}
	wantAll := []string{"alpha-one", "alpha-one-actual", "beta-other", "gamma-probe", "gpt-alpha-two"}
	for _, query := range []string{"?limit=abc", "?limit=201", "?limit=1000"} {
		data := facets(query)
		if got := values(data); !slices.Equal(got, wantAll) || data.HasMore {
			t.Fatalf("%s candidates=%v has_more=%v want all five and no has_more", query, got, data.HasMore)
		}
	}

	// 完整参数一次带上，且这套组合真有唯一正样本：error 与 attempts=2 是相容分类，
	// 不是"成功却重试"的矛盾造数。命中必须精确到 gpt-alpha-two / count 1 / request 来源。
	full := facets("?start_time=" + strconv.FormatInt(base-60, 10) + "&end_time=" + strconv.FormatInt(base+60, 10) +
		"&api_key_id=4102&endpoint=/v1/messages&provider=openai" +
		"&severity=error&retried=1&hide_model_test=1&upstream_model_mismatch=1&search=alpha&q=alp&limit=5")
	if got, want := values(full), []string{"gpt-alpha-two"}; !slices.Equal(got, want) {
		t.Fatalf("full filter combination=%v want %v", got, want)
	}
	if got := itemOf(full, "gpt-alpha-two"); got.Count != 1 || !slices.Equal(got.Sources, []string{"request"}) {
		t.Fatalf("full combination item=%+v want count 1 and sources [request]", got)
	}

	// 校验错误一律 400：时间必须成对且可解析，管理员的 id 参数必须是整数。
	for _, query := range []string{"?start_time=1", "?start_time=abc&end_time=def", "?user_id=abc", "?api_key_id=abc"} {
		call(query, settingAuthAdminToken, http.StatusBadRequest)
	}

	// 普通用户：精确等于自己的三个请求名候选，每个来源都只有 request；actual 名、
	// 他人模型名、他人用户名一个字都不许出现。
	userRec := call("", jwtBearer(t, user), http.StatusOK)
	userData := read(userRec)
	if got, want := values(userData), []string{"alpha-one", "gamma-probe", "gpt-alpha-two"}; !slices.Equal(got, want) {
		t.Fatalf("non-admin candidates=%v want %v", got, want)
	}
	for _, item := range userData.Items {
		if !slices.Equal(item.Sources, []string{"request"}) {
			t.Fatalf("non-admin candidate %q sources=%v want exactly [request]", item.Value, item.Sources)
		}
	}
	for _, secret := range []string{"alpha-one-actual", "beta-other", other.Username} {
		if strings.Contains(userRec.Body.String(), secret) {
			t.Fatalf("non-admin response leaked %q: %s", secret, userRec.Body.String())
		}
	}
	// 普通用户塞 user_id 也不能换到别人的候选集：结果必须逐字相同。
	escalateData := read(call("?user_id="+strconv.Itoa(other.ID), jwtBearer(t, user), http.StatusOK))
	if got, want := values(escalateData), []string{"alpha-one", "gamma-probe", "gpt-alpha-two"}; !slices.Equal(got, want) {
		t.Fatalf("non-admin escalated scope via user_id: %v want %v", got, want)
	}
	// 管理员走 JWT 也能拿到同样的结果（不是只有静态 admin token 能用）。
	adminData := read(call("", jwtBearer(t, admin), http.StatusOK))
	if !slices.Equal(values(adminData), wantAll) {
		t.Fatalf("admin JWT candidates=%v want %v", values(adminData), wantAll)
	}
}

func TestLogModelFacetsRouteAndAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	user, err := op.UserCreate(model.UserCreateRequest{Username: "facet-route-user", Password: "temporary-password", Role: model.UserRoleUser, Status: model.UserStatusActive}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("reset temporary test logs: %v", err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	row := model.RelayLog{ID: 4201, Time: time.Now().Unix(), UserID: user.ID, APIKeyID: 4201, RequestModelName: "route-model", Severity: model.RelayLogSeveritySuccess, TotalAttempts: 1}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}

	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatal(err)
	}
	const facetPath = "/api/v1/log/model-facets"
	var hasFacets, hasDetail bool
	for _, route := range engine.Routes() {
		switch route.Method + " " + route.Path {
		case http.MethodGet + " " + facetPath:
			hasFacets = true
		case http.MethodGet + " /api/v1/log/:id":
			hasDetail = true
		}
	}
	if !hasFacets || !hasDetail {
		t.Fatalf("route table must hold both the facet route and /:id (facets=%v detail=%v)", hasFacets, hasDetail)
	}

	do := func(target, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	// middleware.Auth() 的真实行为：完全没带凭证是 400，带了但坏掉才是 401。
	if rec := do(facetPath, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no credential: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := do(facetPath, "definitely-not-a-valid-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad credential: status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, bearer := range []string{jwtBearer(t, user), jwtBearer(t, admin), settingAuthAdminToken} {
		rec := do(facetPath, bearer)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items"`) {
			t.Fatalf("authenticated call status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// /:id 必须仍然解析成 getLog（不存在的 id = 404），不能被静态路由吃掉或反过来。
	detail := do("/api/v1/log/123456", jwtBearer(t, admin))
	if detail.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/log/:id must still reach getLog, status=%d body=%s", detail.Code, detail.Body.String())
	}
	// 而 /model-facets 必须落到本 handler：getLog 对非数字 id 只会回 400 Invalid parameter。
	facet := do(facetPath, jwtBearer(t, admin))
	if facet.Code != http.StatusOK || strings.Contains(facet.Body.String(), "Invalid parameter") {
		t.Fatalf("facet path was resolved by /:id: status=%d body=%s", facet.Code, facet.Body.String())
	}
}
