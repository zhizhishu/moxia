package relay

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// 异步生图结果准入（D-IMG-P1-2）的单元回归。
//
// 这一层守的是"什么叫可交付"：2xx 里的错误对象、空 data、任何一项既没有可用 http(s)
// URL 又没有真正非空 b64_json、以及超过 result 列容量的结果，都不许被当成 completed。
// 执行器（internal/task/image_task_poll.go）据此判 failed + 退款。

// 1x1 PNG 的 base64：真实上游最常见的 b64 形状。
const imageTaskTestPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

func TestImageTaskResultPayloadCheckedRejectsUndeliverable(t *testing.T) {
	placeholder := "(omitted: 4096 bytes of base64 image data)"
	oversized := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", imageTaskResultLimit)))

	cases := []struct {
		name string
		body string
		want string // rejectReason 必须含这个片段
	}{
		{"error object", `{"error":{"message":"content policy violation"}}`, "error object"},
		{"error string", `{"error":"upstream said no"}`, "error object"},
		{"error empty object", `{"error":{}}`, "error object"},
		{"error empty array", `{"error":[]}`, "error object"},
		{"error empty string", `{"error":""}`, "error object"},
		{"error false", `{"error":false}`, "error object"},
		{"error type", `{"type":"error","message":"boom"}`, "error object"},
		{"object error", `{"object":"error","message":"boom"}`, "error object"},
		{"failed status", `{"status":"failed","data":[{"url":"https://img.example/a.png"}]}`, "error object"},
		{"no json", `<!doctype html><html><body>blocked</body></html>`, "not a JSON image result"},
		{"empty body", ``, "not a JSON image result"},
		{"missing data", `{"created":1700000000}`, "no image data"},
		{"null data", `{"data":null}`, "no image data"},
		{"empty data", `{"data":[]}`, "no image data"},
		{"data not array", `{"data":{"url":"https://img.example/a.png"}}`, "no image data"},
		{"top level url only", `{"url":"https://img.example/a.png"}`, "no image data"},
		{"item not object", `{"data":["https://img.example/a.png"]}`, "is not an object"},
		{"item empty", `{"data":[{}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"empty b64", `{"data":[{"b64_json":""}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"invalid b64", `{"data":[{"b64_json":"!!!"}]}`, "not valid non-empty base64"},
		{"placeholder b64", `{"data":[{"b64_json":"` + placeholder + `"}]}`, "not valid non-empty base64"},
		{"non-image url", `{"data":[{"url":"data:image/png;base64,AAAA"}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"javascript url", `{"data":[{"url":"javascript:alert(1)"}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"javascript top level url", `{"url":"javascript:alert(1)","data":[{"revised_prompt":"x"}]}`, "image item 1"},
		{"relative url", `{"data":[{"url":"/var/tmp/a.png"}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"empty url", `{"data":[{"url":"   "}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"ftp url", `{"data":[{"url":"ftp://img.example/a.png"}]}`, "neither a non-empty b64_json nor an http(s) URL"},
		{"multi: one good one bad", `{"data":[{"url":"https://img.example/a.png"},{"revised_prompt":"x"}]}`, "image item 2"},
		{"oversized single image", `{"data":[{"b64_json":"` + oversized + `"}]}`, "more than the"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(tc.body))
			if resultJSON != "" || imageURL != "" {
				t.Fatalf("undeliverable body produced result=%q url=%q", resultJSON, imageURL)
			}
			if !strings.Contains(rejectReason, tc.want) {
				t.Fatalf("rejectReason = %q, want it to contain %q", rejectReason, tc.want)
			}
			// 两返回值的旧入口必须给出同一个判断（不返回"看起来有结果"的东西）。
			if legacy, legacyURL := ImageTaskResultPayload([]byte(tc.body)); legacy != "" || legacyURL != "" {
				t.Fatalf("ImageTaskResultPayload returned (%q, %q) for an undeliverable body", legacy, legacyURL)
			}
		})
	}
}

// 可交付的结果必须**保真**：b64 原样留在 result 里（绝不换成占位符），URL 照旧取第一张。
func TestImageTaskResultPayloadCheckedPreservesDeliverables(t *testing.T) {
	t.Run("url only", func(t *testing.T) {
		resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(`{"created":1700000000,"data":[{"url":"https://img.example/ok.png","revised_prompt":"a fox"}]}`))
		if rejectReason != "" {
			t.Fatalf("unexpected rejection: %s", rejectReason)
		}
		if imageURL != "https://img.example/ok.png" {
			t.Fatalf("imageURL = %q", imageURL)
		}
		if !strings.Contains(resultJSON, "img.example/ok.png") || !strings.Contains(resultJSON, "a fox") {
			t.Fatalf("result lost diagnostic fields: %s", resultJSON)
		}
	})

	t.Run("b64 only keeps the image bytes", func(t *testing.T) {
		resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(`{"data":[{"b64_json":"` + imageTaskTestPNGBase64 + `"}]}`))
		if rejectReason != "" {
			t.Fatalf("unexpected rejection: %s", rejectReason)
		}
		if imageURL != "" {
			t.Fatalf("imageURL = %q, want empty for a b64-only result", imageURL)
		}
		if !json.Valid([]byte(resultJSON)) {
			t.Fatalf("result is not valid JSON: %q", resultJSON)
		}
		if !strings.Contains(resultJSON, imageTaskTestPNGBase64) {
			t.Fatalf("result dropped the base64 image bytes: %s", resultJSON)
		}
		if strings.Contains(resultJSON, "omitted") {
			t.Fatalf("result still writes an omission placeholder: %s", resultJSON)
		}
		// 解码回来的字节必须与上游给的完全一致（"保真"的可执行判据）。
		var decoded struct {
			Data []struct {
				B64 string `json:"b64_json"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultJSON), &decoded); err != nil || len(decoded.Data) != 1 {
			t.Fatalf("decode result: %v (%s)", err, resultJSON)
		}
		if decoded.Data[0].B64 != imageTaskTestPNGBase64 {
			t.Fatalf("b64 bytes changed: %q", decoded.Data[0].B64)
		}
	})

	t.Run("error null is tolerated when an image is delivered", func(t *testing.T) {
		// 用户口径：只有**非 null** 的 error 字段算错误包。error:null 是明确空值，
		// 兼容放行（上游常见的 {"error":null, "data":[...]} 形状）。
		resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(`{"error":null,"data":[{"url":"https://img.example/ok.png"}]}`))
		if rejectReason != "" {
			t.Fatalf("error:null with a real image must be accepted, got %q", rejectReason)
		}
		if imageURL != "https://img.example/ok.png" || !strings.Contains(resultJSON, "img.example/ok.png") {
			t.Fatalf("result = (%q, %q)", resultJSON, imageURL)
		}
	})

	t.Run("image_url never points outside http(s)", func(t *testing.T) {
		// 复现 C1-MED：顶层是 javascript: 而 data 里有正常图时，image_url 必须取那张
		// 正常图，绝不能回一个点开就执行脚本的地址。
		body := `{"url":"javascript:alert(1)","data":[{"url":"https://img.example/real.png"}]}`
		resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(body))
		if rejectReason != "" {
			t.Fatalf("unexpected rejection: %s", rejectReason)
		}
		if imageURL != "https://img.example/real.png" {
			t.Fatalf("imageURL = %q, want the http(s) url from data[]", imageURL)
		}
		// 落库的 result 里那段 javascript: 文本可以留着（它只是上游原文），但对外提取的
		// image_url 不能是它——上面已经钉住。
		if !strings.Contains(resultJSON, "img.example/real.png") {
			t.Fatalf("result lost the data url: %s", resultJSON)
		}
		// 顶层 http(s) 照旧优先。
		if _, topURL, _ := ImageTaskResultPayloadChecked([]byte(`{"url":"https://img.example/top.png","data":[{"url":"https://img.example/real.png"}]}`)); topURL != "https://img.example/top.png" {
			t.Fatalf("top-level http(s) url = %q, want it first", topURL)
		}
	})

	t.Run("multi image keeps every item", func(t *testing.T) {
		body := `{"data":[{"url":"https://img.example/1.png"},{"b64_json":"` + imageTaskTestPNGBase64 + `"},{"b64_json":"QUJD"}]}`
		resultJSON, imageURL, rejectReason := ImageTaskResultPayloadChecked([]byte(body))
		if rejectReason != "" {
			t.Fatalf("unexpected rejection: %s", rejectReason)
		}
		if imageURL != "https://img.example/1.png" {
			t.Fatalf("imageURL = %q", imageURL)
		}
		var decoded struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultJSON), &decoded); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if len(decoded.Data) != 3 {
			t.Fatalf("data items = %d, want 3 (every deliverable must be kept)", len(decoded.Data))
		}
		if decoded.Data[1]["b64_json"] != imageTaskTestPNGBase64 || decoded.Data[2]["b64_json"] != "QUJD" {
			t.Fatalf("multi-image b64 payloads were altered: %+v", decoded.Data)
		}
	})

	t.Run("url safe base64 and wrapped base64", func(t *testing.T) {
		urlSafe := base64.URLEncoding.EncodeToString([]byte("image-bytes"))
		wrapped := imageTaskTestPNGBase64[:16] + "\n" + imageTaskTestPNGBase64[16:]
		for name, b64 := range map[string]string{"urlsafe": urlSafe, "wrapped": wrapped} {
			raw, err := json.Marshal(map[string]any{"data": []map[string]any{{"b64_json": b64}}})
			if err != nil {
				t.Fatalf("marshal %s payload: %v", name, err)
			}
			if _, _, rejectReason := ImageTaskResultPayloadChecked(raw); rejectReason != "" {
				t.Fatalf("%s base64 rejected: %s", name, rejectReason)
			}
		}
	})
}

// 超出 result 列容量的结果不许"截断后记成功"：必须给出可读原因，交给执行器退款。
func TestImageTaskResultPayloadCheckedRejectsOversizedResult(t *testing.T) {
	// 每张图都在单张上限以内，但加起来超过整列上限。
	chunk := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("y", imageTaskResultLimit/2-64)))
	body := `{"data":[{"b64_json":"` + chunk + `"},{"b64_json":"` + chunk + `"}]}`
	resultJSON, _, rejectReason := ImageTaskResultPayloadChecked([]byte(body))
	if resultJSON != "" {
		t.Fatalf("oversized result was stored (%d bytes)", len(resultJSON))
	}
	if !strings.Contains(rejectReason, "more than the") {
		t.Fatalf("rejectReason = %q, want the storage limit spelled out", rejectReason)
	}
}

// 日志副本：b64 换成字节数提示，URL 与其余字段原样保留；落库的结果不受影响。
func TestImageTaskResultLogPayloadStripsBase64OnlyForLog(t *testing.T) {
	stored, _, rejectReason := ImageTaskResultPayloadChecked([]byte(`{"created":1,"data":[{"url":"https://img.example/ok.png","b64_json":"` + imageTaskTestPNGBase64 + `"}]}`))
	if rejectReason != "" {
		t.Fatalf("unexpected rejection: %s", rejectReason)
	}
	logged := ImageTaskResultLogPayload(stored)
	if !json.Valid([]byte(logged)) {
		t.Fatalf("log payload is not valid JSON: %q", logged)
	}
	if strings.Contains(logged, imageTaskTestPNGBase64) || !strings.Contains(logged, "omitted from the log") {
		t.Fatalf("log payload must not carry the image bytes: %s", logged)
	}
	if !strings.Contains(logged, "img.example/ok.png") {
		t.Fatalf("log payload lost the url: %s", logged)
	}
	if !strings.Contains(stored, imageTaskTestPNGBase64) {
		t.Fatal("the stored result must keep the image bytes")
	}
	// 空/非 JSON 输入原样返回（日志侧不该因为解析失败而崩）。
	if got := ImageTaskResultLogPayload("  "); got != "" {
		t.Fatalf("blank payload = %q, want empty", got)
	}
	if got := ImageTaskResultLogPayload("not json"); got != "not json" {
		t.Fatalf("non-JSON payload = %q, want it verbatim", got)
	}
}
