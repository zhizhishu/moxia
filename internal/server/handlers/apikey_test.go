package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// /api/v1/apikey/list 的 scope / user_id 作用域：走真实路由（真实 Auth + 真实 handler）。
// 无参行为必须原样保持（管理员全站非访客、普通用户本人非访客），加参数才收窄。

func seedScopeAPIKey(t *testing.T, env userAdminEnv, owner model.User, name, secret string, guest bool) model.APIKey {
	t.Helper()
	key := model.APIKey{UserID: owner.ID, Name: name, APIKey: secret, Enabled: true, Guest: guest}
	if err := op.APIKeyCreate(&key, env.ctx); err != nil {
		t.Fatalf("create api key %s: %v", name, err)
	}
	return key
}

// scopeKeyIDs 把列表响应解成 id 集合：断言「只有某几把」比子串匹配稳。
func scopeKeyIDs(t *testing.T, data json.RawMessage) map[int]bool {
	t.Helper()
	var keys []model.APIKey
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatalf("decode api key list: %v (%s)", err, data)
	}
	ids := make(map[int]bool, len(keys))
	for _, key := range keys {
		ids[key.ID] = true
	}
	return ids
}

func wantScopeKeys(t *testing.T, label string, got map[int]bool, want ...model.APIKey) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d keys %v, want %d", label, len(got), got, len(want))
	}
	for _, key := range want {
		if !got[key.ID] {
			t.Fatalf("%s: missing key %d (%s); got %v", label, key.ID, key.Name, got)
		}
	}
}

func TestAPIKeyListScopeAndUserIDMatrix(t *testing.T) {
	env := setupUserAdminEnv(t)
	alice := env.newUser(t, "scope-alice", 0)
	bob := env.newUser(t, "scope-bob", 0)
	adminKey := seedScopeAPIKey(t, env, env.admin, "scope-admin", "sk-moxia-scope-admin", false)
	aliceKey := seedScopeAPIKey(t, env, alice, "scope-alice", "sk-moxia-scope-alice", false)
	bobKey := seedScopeAPIKey(t, env, bob, "scope-bob", "sk-moxia-scope-bob", false)
	// 访客 Key：普通列表里永远不出现（无参兼容断言的一部分）。
	seedScopeAPIKey(t, env, env.admin, "scope-guest", "sk-moxia-scope-guest", true)
	aliceToken := jwtBearer(t, alice)

	list := func(label, target, token string) map[int]bool {
		t.Helper()
		rec, data := env.do(t, http.MethodGet, target, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", label, rec.Code, rec.Body.String())
		}
		return scopeKeyIDs(t, data)
	}
	refuse := func(label, target, token string, want int) {
		t.Helper()
		rec, _ := env.do(t, http.MethodGet, target, token, nil)
		if rec.Code != want {
			t.Fatalf("%s: got %d want %d (%s)", label, rec.Code, want, rec.Body.String())
		}
	}

	// 无参兼容：管理员全站非访客；普通用户本人非访客。
	wantScopeKeys(t, "admin no params", list("admin no params", "/api/v1/apikey/list", env.token), adminKey, aliceKey, bobKey)
	wantScopeKeys(t, "admin scope=all", list("admin scope=all", "/api/v1/apikey/list?scope=all", env.token), adminKey, aliceKey, bobKey)
	wantScopeKeys(t, "alice no params", list("alice no params", "/api/v1/apikey/list", aliceToken), aliceKey)

	// scope=mine / user_id=N 收窄到单个用户；all+user_id 按 user_id 筛。
	wantScopeKeys(t, "admin scope=mine", list("admin scope=mine", "/api/v1/apikey/list?scope=mine", env.token), adminKey)
	wantScopeKeys(t, "admin user_id=alice", list("admin user_id=alice", "/api/v1/apikey/list?user_id="+strconv.Itoa(alice.ID), env.token), aliceKey)
	wantScopeKeys(t, "admin scope=all&user_id=bob", list("admin scope=all&user_id=bob", "/api/v1/apikey/list?scope=all&user_id="+strconv.Itoa(bob.ID), env.token), bobKey)
	wantScopeKeys(t, "alice scope=mine", list("alice scope=mine", "/api/v1/apikey/list?scope=mine", aliceToken), aliceKey)

	// 不存在的 user_id：空列表（不是 400）。
	if ids := list("admin unknown user_id", "/api/v1/apikey/list?user_id=987654", env.token); len(ids) != 0 {
		t.Fatalf("unknown user_id must return an empty list, got %v", ids)
	}

	// 普通用户越权：403。
	for _, target := range []string{
		"/api/v1/apikey/list?scope=all",
		"/api/v1/apikey/list?scope=all&user_id=" + strconv.Itoa(bob.ID),
		"/api/v1/apikey/list?user_id=" + strconv.Itoa(bob.ID),
	} {
		refuse("alice "+target, target, aliceToken, http.StatusForbidden)
	}

	// 非法参数 / mine+user_id 冲突：400（不是 403，也不是 500）。
	for _, target := range []string{
		"/api/v1/apikey/list?scope=bogus",
		"/api/v1/apikey/list?scope=MINE",
		"/api/v1/apikey/list?user_id=abc",
		"/api/v1/apikey/list?user_id=0",
		"/api/v1/apikey/list?user_id=-3",
		"/api/v1/apikey/list?user_id=1.5",
		"/api/v1/apikey/list?scope=mine&user_id=" + strconv.Itoa(alice.ID),
	} {
		refuse("alice "+target, target, aliceToken, http.StatusBadRequest)
	}
	for _, target := range []string{
		"/api/v1/apikey/list?scope=bogus",
		"/api/v1/apikey/list?scope=MINE",
		"/api/v1/apikey/list?user_id=abc",
		"/api/v1/apikey/list?user_id=0",
		"/api/v1/apikey/list?scope=mine&user_id=" + strconv.Itoa(bob.ID),
	} {
		refuse("admin "+target, target, env.token, http.StatusBadRequest)
	}

	// 响应形状不变：仍是完整 Key（api_key 字段在），别的客户端依赖它。
	rec, data := env.do(t, http.MethodGet, "/api/v1/apikey/list", aliceToken, nil)
	if rec.Code != http.StatusOK || !strings.Contains(string(data), `"api_key":"sk-moxia-scope-alice"`) || !strings.Contains(string(data), `"last_used_at":0`) {
		t.Fatalf("list shape changed: %d %s", rec.Code, data)
	}
}
