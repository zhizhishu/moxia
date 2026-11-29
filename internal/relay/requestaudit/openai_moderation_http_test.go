package requestaudit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// openai_moderation_http_test.go — NewChannelModerationCaller 对假上游的端到端形状
// （计划 TestOpenAIModerationCategoriesAndInputs 的 HTTP 部分）。httptest 本地服务，
// 绝不打真实上游。

// fakeResolver 把 baseURL/key 直接递给 fn（绕过闸门，纯 HTTP 形状测试）。
func fakeResolver(_ context.Context, channelID int, est int64, fn func(baseURL, key string, client *http.Client, admit AdmitAuditCall) (int, error)) error {
	_, err := fn(testModerationServer.URL, "sk-test", nil, func(context.Context) (func(), error) {
		return func() {}, nil
	})
	return err
}

var testModerationServer *httptest.Server

func withModerationServer(t *testing.T, handler http.HandlerFunc, run func(caller OpenAIModerationCaller)) {
	t.Helper()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	prev := testModerationServer
	testModerationServer = srv
	defer func() { testModerationServer = prev }()
	caller := NewChannelModerationCaller(fakeResolver)
	run(caller)
}

func chatSample(text string) []byte {
	body, _ := json.Marshal(map[string]any{
		"model":    "gpt-x",
		"messages": []map[string]any{{"role": "user", "content": text}},
	})
	return body
}

func moderationTextInput(text string) ModerationInput {
	return extractModerationInput(RequestInput{Body: chatSample(text)})
}

// 200 + 标准响应：类别与分数原样传出，called=true。
func TestModerationCallerSuccess(t *testing.T) {
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/moderations") {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		var req moderationAPIRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "omni-moderation-latest" {
			t.Errorf("model = %q", req.Model)
		}
		// 纯文本 input 应直接是 string。
		if s, ok := req.Input.(string); !ok || !strings.Contains(s, "hello") {
			t.Errorf("input = %#v", req.Input)
		}
		w.Write([]byte(`{"results":[{"flagged":true,"categories":{"hate":true},"category_scores":{"hate":0.92}}]}`))
	}, func(caller OpenAIModerationCaller) {
		result, called, err := caller(context.Background(), 70, "omni-moderation-latest", moderationTextInput("hello world"))
		if err != nil || !called || result == nil {
			t.Fatalf("err=%v called=%v result=%+v", err, called, result)
		}
		if !result.Categories["hate"] || result.CategoryScores["hate"] != 0.92 {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestAuditCallersDoNotAdmitUnbuildableRequest(t *testing.T) {
	admissions := 0
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn("://invalid", "test-key", nil, func(context.Context) (func(), error) {
			admissions++
			return func() {}, nil
		})
		return err
	}
	ctx := context.Background()
	_, called, err := NewChannelDecisionsCaller(resolve)(ctx, SampleContext{ChannelID: 1, Model: "m", Sample: chatSample("x")}, nil)
	if err == nil || called || admissions != 0 {
		t.Fatalf("decisions: error=%v called=%t admissions=%d", err, called, admissions)
	}
	_, called, err = NewChannelModerationCaller(resolve)(ctx, 1, "m", moderationTextInput("x"))
	if err == nil || called || admissions != 0 {
		t.Fatalf("moderation: error=%v called=%t admissions=%d", err, called, admissions)
	}
}

// 429：错误 + called=true（「真实发起遇到 429 也计调用 1」）。
func TestModerationCaller429CountsCall(t *testing.T) {
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}, func(caller OpenAIModerationCaller) {
		_, called, err := caller(context.Background(), 70, "m", moderationTextInput("x"))
		if err == nil {
			t.Fatal("429 should error")
		}
		if !called {
			t.Fatal("429 must count as a call")
		}
	})
}

// 超时（服务睡到超过 3s 预算——用短 ctx 模拟）：错误 + called=true。
func TestModerationCallerTimeoutCountsCall(t *testing.T) {
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}, func(caller OpenAIModerationCaller) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		_, called, err := caller(ctx, 70, "m", moderationTextInput("x"))
		if err == nil {
			t.Fatal("timeout should error")
		}
		if !called {
			t.Fatal("timeout must count as a call")
		}
	})
}

// 无输入（空样本）：不打上游、called=false、无错误。
func TestModerationCallerEmptyInputNoCall(t *testing.T) {
	hits := 0
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
	}, func(caller OpenAIModerationCaller) {
		result, called, err := caller(context.Background(), 70, "m", ModerationInput{Text: "   "})
		if err != nil || called || result != nil {
			t.Fatalf("err=%v called=%v result=%+v", err, called, result)
		}
	})
	if hits != 0 {
		t.Fatalf("upstream hit %d times on empty input", hits)
	}
}

// 不可解析响应：错误，按未审处理（不假装通过）。
func TestModerationCallerUnparseable(t *testing.T) {
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not json"))
	}, func(caller OpenAIModerationCaller) {
		_, _, err := caller(context.Background(), 70, "m", moderationTextInput("x"))
		if err == nil || !strings.Contains(err.Error(), "parse") {
			t.Fatalf("err = %v", err)
		}
	})
}

// 多模态 input：有 data: 图时 input 是结构化数组。
func TestModerationCallerMultimodalInput(t *testing.T) {
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req moderationAPIRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		parts, ok := req.Input.([]any)
		if !ok || len(parts) != 2 {
			t.Errorf("multimodal input = %#v", req.Input)
		}
		w.Write([]byte(`{"results":[{"flagged":false,"categories":{},"category_scores":{}}]}`))
	}, func(caller OpenAIModerationCaller) {
		sample := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`)
		_, called, err := caller(context.Background(), 70, "m", extractModerationInput(RequestInput{Body: sample}))
		if err != nil || !called {
			t.Fatalf("err=%v called=%v", err, called)
		}
	})
}
