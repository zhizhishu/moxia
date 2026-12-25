package batchimage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// D-IMG-P2 的回归：结果下载地址的**初始** URI 也必须是 https。
//
// 【为什么要单测】httpClient 的 CheckRedirect 只拦重定向。上游完全可以在文件 metadata
// 里直接给一个 http 的 downloadUri —— 那一跳带着 x-goog-api-key，明文出门就等于把密钥
// 交给链路上的任何人。所以两处都要钉住：
//  1. validateDownloadHost 对 http 一律拒绝（同 host、自建 http 渠道也不例外）；
//  2. OpenResult 拿到 http downloadUri 后**一个下载请求都不发**，只在本地报错。
func TestValidateDownloadHostRefusesPlainHTTP(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		baseURL string
		wantErr bool
	}{
		{"https googleapis content host", "https://storage.googleapis.com/x", "", false},
		{"https same host as channel", "https://my-relay.example/file", "https://my-relay.example", false},
		{"http googleapis content host", "http://storage.googleapis.com/x", "", true},
		{"http same host as channel", "http://my-relay.example/file", "https://my-relay.example", true},
		{"http channel configured over http", "http://self-hosted.example/file", "http://self-hosted.example", true},
		{"foreign host", "https://evil.example/file", "https://my-relay.example", true},
		{"unsupported scheme", "gs://bucket/object", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateDownloadHost(tc.url, tc.baseURL)
			if tc.wantErr && err == nil {
				t.Fatalf("want an error for %q (the api key must never travel in cleartext)", tc.url)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr && err != nil &&
				!strings.Contains(err.Error(), "https") && !strings.Contains(err.Error(), "refusing") {
				t.Errorf("error = %v, want it to name the https requirement or the refused host", err)
			}
		})
	}
}

// OpenResult：metadata 回一个明文 http 的 downloadUri 时本地拒绝，绝不带密钥出站。
func TestGeminiOpenResultRefusesHTTPDownloadURI(t *testing.T) {
	var downloadHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1beta/files/"):
			// 上游直接给一个 http 的下载地址（同 host，所以主机校验本身会通过）。
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"downloadUri":"http://`+r.Host+`/download/result.jsonl"}`)
		case r.URL.Path == "/download/result.jsonl":
			downloadHits.Add(1)
			_, _ = io.WriteString(w, `{"key":"a"}`+"\n")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	provider := &geminiProvider{client: server.Client()}
	reader, err := provider.OpenResult(t.Context(), ResultRequest{
		Channel:   ChannelContext{APIKey: "track4-fixture-key", BaseURL: server.URL},
		OutputRef: "files/track4-result",
	})
	if reader != nil {
		_ = reader.Close()
	}
	if err == nil {
		t.Fatal("OpenResult accepted a plain-http download uri")
	}
	if !strings.Contains(err.Error(), "https") {
		t.Fatalf("error = %v, want it to name the https requirement", err)
	}
	if downloadHits.Load() != 0 {
		t.Fatal("a plain-http download was attempted: the api key would have left in cleartext")
	}
}

// 反向对照：https 的下载照常可用（修复不许把正常下载一起打死）。
func TestGeminiOpenResultFollowsHTTPSDownload(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertUnifiedBatchImageUA(t, r, "gemini result")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1beta/files/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"downloadUri":"https://`+r.Host+`/download/result.jsonl"}`)
		case r.URL.Path == "/download/result.jsonl":
			if got := r.Header.Get("x-goog-api-key"); got != "track4-fixture-key" {
				t.Errorf("download must carry the api key header, got %q", got)
			}
			_, _ = io.WriteString(w, `{"key":"a"}`+"\n")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	provider := &geminiProvider{client: server.Client()}
	reader, err := provider.OpenResult(t.Context(), ResultRequest{
		Channel:   ChannelContext{APIKey: "track4-fixture-key", BaseURL: server.URL},
		OutputRef: "files/track4-result",
	})
	if err != nil {
		t.Fatalf("https download must still work: %v", err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	if !strings.Contains(string(body), `"key":"a"`) {
		t.Fatalf("result body = %q, want the upstream jsonl", string(body))
	}
}
