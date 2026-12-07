package middleware

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

// 线上顺序：StaticEmbed 先 Use，随后才注册路由；/api 与 /mcp 必须落到路由上。
func staticTestEngine(files fstest.MapFS) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(StaticEmbed("/", files))
	r.GET("/api/ping", func(c *gin.Context) { c.String(http.StatusOK, "api-ping") })
	r.POST("/mcp", func(c *gin.Context) { c.String(http.StatusOK, "mcp-body") })
	return r
}

func serveStatic(t *testing.T, r *gin.Engine, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func requireHeader(t *testing.T, rec *httptest.ResponseRecorder, name, want string) {
	t.Helper()
	if got := rec.Header().Get(name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func TestStaticEmbedHomepageAndServiceWorkerAreNoCache(t *testing.T) {
	r := staticTestEngine(fstest.MapFS{
		"index.html": {Data: []byte("<html>homepage</html>")},
		"sw.js":      {Data: []byte("// tombstone")},
	})
	for _, path := range []string{"/", "/sw.js"} {
		rec := serveStatic(t, r, http.MethodGet, path)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("%s: status = %d, body len = %d, want 200 with a body", path, rec.Code, rec.Body.Len())
		}
		requireHeader(t, rec, "Cache-Control", "no-cache")
		// 中间件不生成 ETag：嵌入 FS 没有可靠的校验器，也不要假装有。
		requireHeader(t, rec, "ETag", "")
	}
}

func TestStaticEmbedHashedChunksAreImmutable(t *testing.T) {
	r := staticTestEngine(fstest.MapFS{"_next/static/chunks/app.js": {Data: []byte("chunk-app")}})
	rec := serveStatic(t, r, http.MethodGet, "/_next/static/chunks/app.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "chunk-app" {
		t.Fatalf("status = %d, body = %q, want 200 + chunk-app", rec.Code, rec.Body.String())
	}
	requireHeader(t, rec, "Cache-Control", "public, max-age=31536000, immutable")
	requireHeader(t, rec, "ETag", "")
}

func TestStaticEmbedMissingChunkIsPlainText404(t *testing.T) {
	r := staticTestEngine(fstest.MapFS{"_next/static/chunks/app.js": {Data: []byte("chunk-app")}})
	rec := serveStatic(t, r, http.MethodGet, "/_next/static/chunks/old.js")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Fatalf("missing chunk must not be immutable: Cache-Control = %q", cc)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/plain") || strings.Contains(strings.ToLower(ct), "html") {
		t.Fatalf("Content-Type = %q, want text/plain, non-HTML", ct)
	}
	if body := strings.ToLower(rec.Body.String()); strings.Contains(body, "<html") {
		t.Fatalf("body = %q, must not be an HTML document", rec.Body.String())
	}
}

func TestStaticEmbedLetsAPIAndMCPThrough(t *testing.T) {
	// 同名文件存在也必须让路：放行按路径判断，不靠文件是否存在。
	r := staticTestEngine(fstest.MapFS{
		"api/ping": {Data: []byte("must not serve this file")},
		"mcp":      {Data: []byte("must not serve this file")},
	})
	api := serveStatic(t, r, http.MethodGet, "/api/ping")
	if api.Code != http.StatusOK || api.Body.String() != "api-ping" {
		t.Fatalf("/api/ping: status = %d, body = %q", api.Code, api.Body.String())
	}
	requireHeader(t, api, "Cache-Control", "")

	mcp := serveStatic(t, r, http.MethodPost, "/mcp")
	if mcp.Code != http.StatusOK || mcp.Body.String() != "mcp-body" {
		t.Fatalf("/mcp: status = %d, body = %q", mcp.Code, mcp.Body.String())
	}
}

type countingFS struct {
	inner        fs.FS
	opens, close int
}

func (c *countingFS) Open(name string) (fs.File, error) {
	file, err := c.inner.Open(name)
	if err != nil {
		return nil, err
	}
	c.opens++
	return countingFile{File: file, counted: c}, nil
}

type countingFile struct {
	fs.File
	counted *countingFS
}

func (c countingFile) Close() error {
	c.counted.close++
	return c.File.Close()
}

func (c countingFile) Seek(offset int64, whence int) (int64, error) {
	return c.File.(io.Seeker).Seek(offset, whence)
}

// 探测句柄必须关：http.FileSystem 的实现可能拿着真实文件描述符。
func TestStaticEmbedClosesProbeFileHandle(t *testing.T) {
	counted := &countingFS{inner: fstest.MapFS{"sw.js": {Data: []byte("// tombstone")}}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(static("/", http.FS(counted)))
	if rec := serveStatic(t, r, http.MethodGet, "/sw.js"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if counted.opens == 0 {
		t.Fatal("no Open call recorded")
	}
	if counted.opens != counted.close {
		t.Fatalf("opened %d files, closed %d: probe handle leaked", counted.opens, counted.close)
	}
}
