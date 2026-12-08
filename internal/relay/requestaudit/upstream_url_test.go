package requestaudit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// upstream_url_test.go — decisions / moderations 的 base URL 拼装回归。
// 全部使用中性主机名 upstream.example，不打真实上游；HTTP 形状用 httptest。
//
// 旧实现是「尾斜杠裁掉 + 结尾 /v1 就少接一段」的字符串拼法，这些形状会拼错：
//   - base 已是完整端点（…/v1/decisions、…/v1/chat/completions）→ 端点叠两遍；
//   - base 带 query（…/v1?api-version=1）→ query 被拼进路径。
// 现在统一走 xurl 的既有助手（本 lane 只读该包）。

func TestAuditEndpointURLShapes(t *testing.T) {
	cases := []struct {
		name     string
		base     string
		endpoint string
		want     string
	}{
		{"root", "https://upstream.example", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"root query", "https://upstream.example?api-version=1", "/v1/decisions", "https://upstream.example/v1/decisions?api-version=1"},
		{"v1", "https://upstream.example/v1", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"v1 trailing slash", "https://upstream.example/v1/", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"prefix", "https://upstream.example/openai/v1", "/v1/decisions", "https://upstream.example/openai/v1/decisions"},
		{"prefix query", "https://upstream.example/openai/v1?api-version=1", "/v1/decisions", "https://upstream.example/openai/v1/decisions?api-version=1"},
		{"full chat", "https://upstream.example/v1/chat/completions", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full chat trailing slash", "https://upstream.example/v1/chat/completions/", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full chat query", "https://upstream.example/v1/chat/completions?api-version=1", "/v1/decisions", "https://upstream.example/v1/decisions?api-version=1"},
		{"full chat vendor prefix", "https://upstream.example/api/paas/v4/chat/completions", "/v1/decisions", "https://upstream.example/api/paas/v4/v1/decisions"},
		{"full responses", "https://upstream.example/v1/responses", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full systemone", "https://upstream.example/v1/systemone", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full decisions idempotent", "https://upstream.example/v1/decisions", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full decisions trailing slash", "https://upstream.example/v1/decisions/", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"full decisions query", "https://upstream.example/v1/decisions?api-version=1", "/v1/decisions", "https://upstream.example/v1/decisions?api-version=1"},
		{"moderations base to decisions", "https://upstream.example/v1/moderations", "/v1/decisions", "https://upstream.example/v1/decisions"},
		{"root to moderations", "https://upstream.example", "/v1/moderations", "https://upstream.example/v1/moderations"},
		{"v1 trailing slash to moderations", "https://upstream.example/v1/", "/v1/moderations", "https://upstream.example/v1/moderations"},
		{"full chat to moderations", "https://upstream.example/v1/chat/completions", "/v1/moderations", "https://upstream.example/v1/moderations"},
		{"decisions base to moderations", "https://upstream.example/v1/decisions", "/v1/moderations", "https://upstream.example/v1/moderations"},
		{"full moderations idempotent query", "https://upstream.example/v1/moderations?api-version=1", "/v1/moderations", "https://upstream.example/v1/moderations?api-version=1"},
		{"port kept", "https://upstream.example:8443/v1", "/v1/decisions", "https://upstream.example:8443/v1/decisions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := auditEndpointURL(tc.base, tc.endpoint)
			if err != nil {
				t.Fatalf("auditEndpointURL(%q, %q): %v", tc.base, tc.endpoint, err)
			}
			if got != tc.want {
				t.Fatalf("auditEndpointURL(%q, %q) = %q, want %q", tc.base, tc.endpoint, got, tc.want)
			}
		})
	}
}

// 无效 base_url 必须报错且不回显原值：它可能带 userinfo 或 query 里的 key，错误会进
// 日志与审查记录（method.Reason）。
func TestAuditEndpointURLRejectsInvalidWithoutEchoingSecrets(t *testing.T) {
	for _, base := range []string{
		"",
		"   ",
		"not-a-url",
		"://invalid",
		"ftp://upstream.example/v1",
		"https://",
		"https://user:secret@:8080/v1",
		"https://user:secret@upstream.example:99999999/v1",
	} {
		got, err := auditEndpointURL(base, "/v1/decisions")
		if err == nil {
			t.Fatalf("auditEndpointURL(%q) = %q, want error", base, got)
		}
		if got != "" {
			t.Fatalf("auditEndpointURL(%q) returned %q alongside error", base, got)
		}
		msg := err.Error()
		for _, forbidden := range []string{"secret", "upstream.example", "99999999", "8080", "not-a-url"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("error %q echoes the input (%q)", msg, forbidden)
			}
		}
	}
}

// type 6（自定义）渠道存的是最终请求地址：审查端点只能从同源根派生，查询串保留、
// userinfo 丢弃；派生不了的地址原样返回，由拼装层用固定文案拒绝（不回显原值）。
func TestNormalizeAuditBaseURL(t *testing.T) {
	// 普通渠道保持用户填的前缀原样。
	ordinary := "https://upstream.example/openai/v1"
	if got := NormalizeAuditBaseURL(ordinary, false); got != ordinary {
		t.Fatalf("ordinary base changed: %q", got)
	}
	full := "https://user:secret@upstream.example/gateway/proxy/chat/completions?api-version=v9"
	got := NormalizeAuditBaseURL(full, true)
	want := "https://upstream.example?api-version=v9"
	if got != want {
		t.Fatalf("normalized = %q, want %q", got, want)
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "user") {
		t.Fatalf("normalized kept userinfo: %q", got)
	}
	// 派生后再拼 decisions：完整 chat URL 只贡献同源根 + 查询串。
	joined, err := joinDecisionsURL(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://upstream.example/v1/decisions?api-version=v9"; joined != want {
		t.Fatalf("joined = %q, want %q", joined, want)
	}
	// 派生不了的自定义地址原样交给拼装层，拼装层用固定文案拒绝，不回显原值。
	unchanged := NormalizeAuditBaseURL("not-a-url", true)
	if unchanged != "not-a-url" {
		t.Fatalf("rejected custom base should be returned unchanged, got %q", unchanged)
	}
	if _, err := auditEndpointURL(unchanged, "/v1/decisions"); err == nil {
		t.Fatal("invalid custom base must be rejected at join time")
	} else if strings.Contains(err.Error(), "not-a-url") {
		t.Fatalf("join error echoes the stored URL: %v", err)
	}
}

// 端到端形状：base 是完整 chat 端点 + query 时，decisions 实际打到 /v1/decisions 且
// query 原样保留（而不是 /v1/chat/completions/v1/decisions 或把 query 拼进路径）。
// 报文按线上契约走：题目是 {name,type,instructions}（**无 id/text**），回包按
// answers[].name 认题。
func TestDecisionsCallerJoinsFullEndpointBase(t *testing.T) {
	var gotPath, gotQuery string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read decisions request body: %v", err)
		}
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("decisions request body is not JSON: %v (%s)", err, raw)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": []map[string]any{{"type": "predicate", "name": "r1", "probability": 0.9}},
		})
	}))
	defer srv.Close()
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(srv.URL+"/v1/chat/completions?api-version=1", "sk-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	verdicts, called, err := NewChannelDecisionsCaller(resolve)(context.Background(),
		SampleContext{ChannelID: 1, Model: "m", Sample: []byte("body")},
		[]Question{{RuleID: "r1", Query: "q"}})
	if err != nil || !called || verdicts["r1"] != 0.9 {
		t.Fatalf("err=%v called=%t verdicts=%v", err, called, verdicts)
	}
	if gotPath != "/v1/decisions" || gotQuery != "api-version=1" {
		t.Fatalf("upstream path=%q query=%q, want /v1/decisions?api-version=1", gotPath, gotQuery)
	}
	questions, ok := gotBody["questions"].([]any)
	if !ok || len(questions) != 1 {
		t.Fatalf("outbound questions = %#v, want one question", gotBody["questions"])
	}
	question, ok := questions[0].(map[string]any)
	if !ok {
		t.Fatalf("outbound question = %#v, want an object", questions[0])
	}
	if question["name"] != "r1" || question["type"] != "predicate" || question["instructions"] != "q" {
		t.Fatalf("outbound question = %#v, want name/type/instructions", question)
	}
	if _, has := question["id"]; has {
		t.Fatalf("outbound question still carries a legacy id: %#v", question)
	}
	if _, has := question["text"]; has {
		t.Fatalf("outbound question still carries a legacy text: %#v", question)
	}
	if len(question) != 3 {
		t.Fatalf("outbound question has extra fields: %#v", question)
	}
}

// moderations 使用同一套拼装：完整 chat 端点 base + query 也必须落在 /v1/moderations。
func TestModerationCallerJoinsFullEndpointBase(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(`{"results":[{"flagged":false,"categories":{},"category_scores":{}}]}`))
	}))
	defer srv.Close()
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(srv.URL+"/v1/chat/completions?api-version=1", "sk-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	_, called, err := NewChannelModerationCaller(resolve)(context.Background(), 1, "omni-moderation-latest", ModerationInput{Text: "hello"})
	if err != nil || !called {
		t.Fatalf("err=%v called=%t", err, called)
	}
	if gotPath != "/v1/moderations" || gotQuery != "api-version=1" {
		t.Fatalf("upstream path=%q query=%q, want /v1/moderations?api-version=1", gotPath, gotQuery)
	}
}
