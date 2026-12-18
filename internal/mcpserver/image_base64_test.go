package mcpserver

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func wrapBase64CRLF(value string, width int) string {
	if width < 1 {
		width = 1
	}
	var b strings.Builder
	for start := 0; start < len(value); start += width {
		if start > 0 {
			b.WriteString("\r\n")
		}
		end := start + width
		if end > len(value) {
			end = len(value)
		}
		b.WriteString(value[start:end])
	}
	return b.String()
}

func TestDecodedBase64SizeIgnoresOnlyCRLF(t *testing.T) {
	pngSize, err := decodedBase64Size(unitPNG)
	if err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{1, 2, 3, 4, 7, 16, 60, 91} {
		wrapped := wrapBase64CRLF(unitPNG, width)
		if len(wrapped) <= len(unitPNG) {
			t.Fatalf("width %d did not add newlines", width)
		}
		size, err := decodedBase64Size(wrapped)
		if err != nil || size != pngSize {
			t.Fatalf("width %d size=%d err=%v, want %d", width, size, err, pngSize)
		}
		decoded, err := base64.StdEncoding.DecodeString(wrapped)
		if err != nil || len(decoded) != pngSize {
			t.Fatalf("width %d decoded len=%d err=%v, want %d", width, len(decoded), err, pngSize)
		}
		encoded, err := imageBase64Payload("data:image/png;base64," + wrapped)
		if err != nil {
			t.Fatalf("width %d data URL: %v", width, err)
		}
		if size, err := decodedBase64Size(encoded); err != nil || size != pngSize {
			t.Fatalf("width %d data URL size=%d err=%v, want %d", width, size, err, pngSize)
		}
	}
	// Newlines may appear between the final data byte and padding, matching
	// base64.StdEncoding's newline stripping.
	wrappedPadding := unitPNG[:len(unitPNG)-1] + "\r\n="
	if size, err := decodedBase64Size(wrappedPadding); err != nil || size != pngSize {
		t.Fatalf("wrapped padding size=%d err=%v, want %d", size, err, pngSize)
	}
	if decoded, err := base64.StdEncoding.DecodeString(wrappedPadding); err != nil || len(decoded) != pngSize {
		t.Fatalf("wrapped padding decoded len=%d err=%v", len(decoded), err)
	}
	lfWrapped := strings.ReplaceAll(wrapBase64CRLF(unitPNG, 19), "\r\n", "\n")
	if size, err := decodedBase64Size(lfWrapped); err != nil || size != pngSize {
		t.Fatalf("LF-only wrapped size=%d err=%v, want %d", size, err, pngSize)
	}
	// Only CR/LF are ignored. Other whitespace and malformed padding remain invalid.
	for _, bad := range []string{
		"",
		"\r\n",
		" ",
		unitPNG[:10] + " " + unitPNG[10:],
		unitPNG[:10] + "\t" + unitPNG[10:],
		unitPNG[:10] + "\v" + unitPNG[10:],
		unitPNG + "A",
		unitPNG + "=",
		"A",
		"A===",
		"AA=A",
		"AA==AA==",
		"====",
	} {
		if size, err := decodedBase64Size(bad); err == nil {
			t.Fatalf("invalid base64 %q accepted with size %d", bad, size)
		}
	}
	if size, err := decodedBase64Size("\r\nAA==\r\n"); err != nil || size != 1 {
		t.Fatalf("wrapped short base64 size=%d err=%v, want 1", size, err)
	}
	for _, spaced := range []string{
		" " + unitPNG,
		unitPNG + " ",
		"data:image/png;base64, " + unitPNG,
		"data:image/png;base64," + unitPNG + " ",
		"data:image/png;base64,\t" + unitPNG,
	} {
		encoded, err := imageBase64Payload(spaced)
		if err != nil {
			t.Fatalf("wrapper rejected %q: %v", spaced, err)
		}
		if _, err := decodedBase64Size(encoded); err == nil {
			t.Fatalf("space/tab-only wrapper accepted: %q", spaced)
		}
	}
}

func TestInboundBudgetsUseDecodedBytesAcrossCRLF(t *testing.T) {
	pngSize, err := decodedBase64Size(unitPNG)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := wrapBase64CRLF(unitPNG, 13)
	dataURL := "data:image/png;base64," + wrapped
	t.Run("images-and-mask-exact", func(t *testing.T) {
		called := false
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			if len(r.MultipartForm.File["image"]) != 1 || len(r.MultipartForm.File["mask"]) != 1 {
				t.Fatalf("multipart files = %+v", r.MultipartForm.File)
			}
			if got := r.MultipartForm.File["image"][0].Size; got != int64(pngSize) {
				t.Fatalf("image size = %d, want %d", got, pngSize)
			}
			if got := r.MultipartForm.File["mask"][0].Size; got != int64(pngSize) {
				t.Fatalf("mask size = %d, want %d", got, pngSize)
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, unitPNG)
		})
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), editArgs(t, []string{wrapped}, wrapped), true, testImageBudgets(pngSize, 2*pngSize))
		if result == nil || result.IsError || !called {
			t.Fatalf("result = %+v called=%v", result, called)
		}
	})
	t.Run("data-url-and-mask-exact", func(t *testing.T) {
		called := false
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			if got := r.MultipartForm.File["image"][0].Size; got != int64(pngSize) {
				t.Fatalf("image size = %d, want %d", got, pngSize)
			}
			if got := r.MultipartForm.File["mask"][0].Size; got != int64(pngSize) {
				t.Fatalf("mask size = %d, want %d", got, pngSize)
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, unitPNG)
		})
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), editArgs(t, []string{dataURL}, wrapped), true, testImageBudgets(pngSize, 2*pngSize))
		if result == nil || result.IsError || !called {
			t.Fatalf("result = %+v called=%v", result, called)
		}
	})
	t.Run("per-image-decoded-limit", func(t *testing.T) {
		called := false
		handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), editArgs(t, []string{wrapped}, ""), true, testImageBudgets(pngSize-1, 1<<20))
		if called || result == nil || !result.IsError {
			t.Fatalf("result = %+v called=%v", result, called)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "images[0]") || !strings.Contains(text, "per-image limit") {
			t.Fatalf("text = %q", text)
		}
	})
	t.Run("aggregate-decoded-limit-including-mask", func(t *testing.T) {
		called := false
		handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), editArgs(t, []string{wrapped, wrapped}, wrapped), true, testImageBudgets(pngSize, 2*pngSize+10))
		if called || result == nil || !result.IsError {
			t.Fatalf("result = %+v called=%v", result, called)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "images and mask total") || !strings.Contains(text, "combined inbound limit") {
			t.Fatalf("text = %q", text)
		}
	})
	t.Run("mask-per-image-decoded-limit", func(t *testing.T) {
		bigMask := wrapBase64CRLF(base64.StdEncoding.EncodeToString(make([]byte, pngSize+50)), 17)
		called := false
		handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), editArgs(t, []string{wrapped}, bigMask), true, testImageBudgets(pngSize, 1<<20))
		if called || result == nil || !result.IsError {
			t.Fatalf("result = %+v called=%v", result, called)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "mask is") || !strings.Contains(text, "per-image limit") {
			t.Fatalf("text = %q", text)
		}
	})
}

func TestOutputBudgetsUseDecodedBytesAcrossCRLF(t *testing.T) {
	pngSize, err := decodedBase64Size(unitPNG)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := wrapBase64CRLF(unitPNG, 11)
	one := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, wrapped)
	two := fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}]}`, wrapped, wrapped)
	t.Run("single-exact", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(one)) })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, outputBudgets(pngSize, pngSize, 1<<20))
		if result == nil || result.IsError || len(result.Content) != 2 {
			t.Fatalf("result = %+v", result)
		}
		image, ok := result.Content[0].(*mcp.ImageContent)
		if !ok || len(image.Data) != pngSize {
			t.Fatalf("image = %+v", result.Content[0])
		}
	})
	t.Run("two-exact-total", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(two)) })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, outputBudgets(pngSize, 2*pngSize, 1<<20))
		if result == nil || result.IsError || len(result.Content) != 3 {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("single-decoded-limit", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(one)) })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, outputBudgets(pngSize-1, 1<<20, 1<<20))
		if result == nil || !result.IsError {
			t.Fatalf("result = %+v", result)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "per-image output limit") || !strings.Contains(text, "data[0]") {
			t.Fatalf("text = %q", text)
		}
	})
	t.Run("total-decoded-limit", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(two)) })
		result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, outputBudgets(pngSize, 2*pngSize-1, 1<<20))
		if result == nil || result.IsError || len(result.Content) != 2 {
			t.Fatalf("result = %+v", result)
		}
		text := result.Content[1].(*mcp.TextContent).Text
		if !strings.Contains(text, "output budget") {
			t.Fatalf("text = %q", text)
		}
	})
}
