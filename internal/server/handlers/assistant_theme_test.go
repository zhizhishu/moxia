package handlers

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type assistantThemeTestEntry struct {
	name string
	data []byte
}

func assistantThemeTestArchive(t *testing.T, entries ...assistantThemeTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		w, err := zw.Create(entry.name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", entry.name, err)
		}
		if _, err := w.Write(entry.data); err != nil {
			t.Fatalf("write zip entry %q: %v", entry.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func assistantThemeTestStore(t *testing.T, archive []byte) (*assistantThemeStore, string) {
	t.Helper()
	dir := t.TempDir()
	sum := sha256.Sum256(archive)
	return newAssistantThemeStore(dir, int64(len(archive)), hex.EncodeToString(sum[:])), dir
}

func assistantThemeTestEngine(store *assistantThemeStore) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/v1/assistant/theme", func(c *gin.Context) {
		installAssistantThemeWithStore(c, store)
	})
	engine.GET("/api/v1/assistant/theme/:name", func(c *gin.Context) {
		serveAssistantThemeWithStore(c, store)
	})
	return engine
}

func assistantThemePost(engine *gin.Engine, body []byte, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/theme", bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func assistantThemeGet(engine *gin.Engine, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func assistantThemeServeParam(t *testing.T, store *assistantThemeStore, name string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/theme/x", nil)
	c.Params = gin.Params{{Key: "name", Value: name}}
	serveAssistantThemeWithStore(c, store)
	return rec
}

func TestAssistantThemeConstantsAndProductionStore(t *testing.T) {
	if assistantThemeArchiveSize != 10130801 {
		t.Fatalf("archive size = %d", assistantThemeArchiveSize)
	}
	if assistantThemeArchiveSHA256 != "b0c2f4c4e1465dbd5b8090a239df55e54cdef9e7cfbb109ebfb44d46d4059d9e" {
		t.Fatalf("archive sha256 = %q", assistantThemeArchiveSHA256)
	}
	if assistantThemeArchiveName != "moxia-pet.zip" || assistantThemeDataDir != "data" {
		t.Fatalf("archive location = %q/%q", assistantThemeDataDir, assistantThemeArchiveName)
	}
	if assistantThemeMaxEntryBytes != 160281 {
		t.Fatalf("max entry bytes = %d", assistantThemeMaxEntryBytes)
	}
	store := assistantThemeDefaultStore
	if store.expectedSize != assistantThemeArchiveSize || store.expectedSHA256 != assistantThemeArchiveSHA256 {
		t.Fatalf("production store mismatch: size=%d hash=%q", store.expectedSize, store.expectedSHA256)
	}
	if got := store.archivePath(); got != filepath.Join("data", "moxia-pet.zip") {
		t.Fatalf("archive path = %q", got)
	}
}

func TestAssistantThemeInstallValidatesSizeDigestAndPreservesOldArchive(t *testing.T) {
	archive := assistantThemeTestArchive(t,
		assistantThemeTestEntry{name: "light/aaa.apng", data: []byte("apng-v1")},
		assistantThemeTestEntry{name: "dark/bbb.gif", data: []byte("gif-v1")},
		assistantThemeTestEntry{name: "light/idle.svg", data: []byte("<svg>idle-v1</svg>")},
	)
	store, dir := assistantThemeTestStore(t, archive)
	engine := assistantThemeTestEngine(store)
	archivePath := filepath.Join(dir, "moxia-pet.zip")

	t.Run("content type", func(t *testing.T) {
		rec := assistantThemePost(engine, archive, "application/octet-stream")
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d body=%s, want 415", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
			t.Fatalf("archive must not be written, stat err=%v", err)
		}
	})

	t.Run("size and digest", func(t *testing.T) {
		badDigest := append([]byte(nil), archive...)
		badDigest[len(badDigest)-1] ^= 0xff
		cases := []struct {
			name string
			body []byte
			want int
		}{
			{name: "short", body: archive[:len(archive)-1], want: http.StatusBadRequest},
			{name: "long", body: append(append([]byte(nil), archive...), 0), want: http.StatusRequestEntityTooLarge},
			{name: "digest", body: badDigest, want: http.StatusBadRequest},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := assistantThemePost(engine, tc.body, "application/zip")
				if rec.Code != tc.want {
					t.Fatalf("status = %d body=%s, want %d", rec.Code, rec.Body.String(), tc.want)
				}
				if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
					t.Fatalf("archive must not be written, stat err=%v", err)
				}
			})
		}
	})

	t.Run("unknown length over limit is bounded", func(t *testing.T) {
		tooLong := append(append([]byte(nil), archive...), 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/theme", bytes.NewReader(tooLong))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/zip")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d body=%s, want 413", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
			t.Fatalf("archive must not be written, stat err=%v", err)
		}
	})

	t.Run("success then failures keep old archive", func(t *testing.T) {
		rec := assistantThemePost(engine, archive, "application/zip")
		if rec.Code != http.StatusOK {
			t.Fatalf("install status = %d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Code int `json:"code"`
			Data struct {
				Installed bool `json:"installed"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if payload.Code != http.StatusOK || !payload.Data.Installed {
			t.Fatalf("unexpected response: %s", rec.Body.String())
		}
		stored, err := os.ReadFile(archivePath)
		if err != nil {
			t.Fatalf("read archive: %v", err)
		}
		if !bytes.Equal(stored, archive) {
			t.Fatal("stored archive differs from upload")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "moxia-pet.zip" {
			t.Fatalf("unexpected files after install: %v", entries)
		}

		badDigest := append([]byte(nil), archive...)
		badDigest[len(badDigest)-1] ^= 0xff
		for _, tc := range []struct {
			name string
			body []byte
			want int
		}{
			{name: "digest", body: badDigest, want: http.StatusBadRequest},
			{name: "long", body: append(append([]byte(nil), archive...), 0), want: http.StatusRequestEntityTooLarge},
			{name: "short", body: archive[:len(archive)-1], want: http.StatusBadRequest},
		} {
			rec := assistantThemePost(engine, tc.body, "application/zip")
			if rec.Code != tc.want {
				t.Fatalf("%s status = %d body=%s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
			}
			stored, err := os.ReadFile(archivePath)
			if err != nil || !bytes.Equal(stored, archive) {
				t.Fatalf("%s damaged old archive: err=%v", tc.name, err)
			}
		}
		entries, err = os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir after failures: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "moxia-pet.zip" {
			t.Fatalf("temp files left behind: %v", entries)
		}
	})
}

func TestAssistantThemeServeInstalledNotInstalledTraversalAndHeaders(t *testing.T) {
	archive := assistantThemeTestArchive(t,
		assistantThemeTestEntry{name: "light/aaa.apng", data: []byte("apng-bytes")},
		assistantThemeTestEntry{name: "dark/bbb.gif", data: []byte("gif-bytes")},
		assistantThemeTestEntry{name: "light/idle.svg", data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>")},
		assistantThemeTestEntry{name: "secret.svg", data: []byte("TOP-SECRET")},
	)
	store, dir := assistantThemeTestStore(t, archive)
	engine := assistantThemeTestEngine(store)

	rec := assistantThemeGet(engine, "/api/v1/assistant/theme/light-aaa.apng")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("not installed status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatal("not installed response leaked data")
	}

	if rec := assistantThemePost(engine, archive, "application/zip"); rec.Code != http.StatusOK {
		t.Fatalf("install status = %d body=%s", rec.Code, rec.Body.String())
	}

	t.Run("successful reads and headers", func(t *testing.T) {
		cases := []struct {
			name string
			want []byte
			ct   string
			csp  bool
		}{
			{name: "light-aaa.apng", want: []byte("apng-bytes"), ct: "image/apng"},
			{name: "dark-bbb.gif", want: []byte("gif-bytes"), ct: "image/gif"},
			{name: "light-idle.svg", want: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"), ct: "image/svg+xml", csp: true},
		}
		for _, tc := range cases {
			rec := assistantThemeGet(engine, "/api/v1/assistant/theme/"+tc.name)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.want) {
				t.Fatalf("%s body = %q, want %q", tc.name, rec.Body.Bytes(), tc.want)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.ct {
				t.Fatalf("%s content-type = %q, want %q", tc.name, got, tc.ct)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s cache-control = %q", tc.name, got)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("%s nosniff = %q", tc.name, got)
			}
			if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
				t.Fatalf("%s CORP = %q", tc.name, got)
			}
			csp := rec.Header().Get("Content-Security-Policy")
			if tc.csp && (!strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'")) {
				t.Fatalf("%s CSP = %q", tc.name, csp)
			}
		}
		store.cacheMu.RLock()
		cached := len(store.cache)
		store.cacheMu.RUnlock()
		if cached != 3 {
			t.Fatalf("cache entries = %d, want 3", cached)
		}
	})

	t.Run("missing valid asset is 404 and not cached", func(t *testing.T) {
		rec := assistantThemeGet(engine, "/api/v1/assistant/theme/light-missing.svg")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		store.cacheMu.RLock()
		_, cached := store.cache["light/missing.svg"]
		store.cacheMu.RUnlock()
		if cached {
			t.Fatal("missing asset must not be cached")
		}
	})

	t.Run("invalid names and traversal are rejected", func(t *testing.T) {
		names := []string{
			"../secret.svg",
			"..%2Fsecret.svg",
			"light-../secret.svg",
			"light-a/b.svg",
			"light-a\\b.svg",
			"light-.svg",
			"light--a.svg",
			"light-a..svg",
			"light-aaa.apng/",
			"light-aaa.apng\x00",
			"light-aaa.apng?x=1",
			"light-aaa.exe",
			"light-aaa.png",
			"light-aaa.svg.svg",
			"other-aaa.svg",
			"secret.svg",
			"data/moxia-pet.zip",
		}
		for _, name := range names {
			rec := assistantThemeServeParam(t, store, name)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%q status = %d body=%s, want 400", name, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "TOP-SECRET") || strings.Contains(rec.Body.String(), "apng-bytes") {
				t.Fatalf("%q leaked content: %s", name, rec.Body.String())
			}
		}
		routeTargets := []string{
			"/api/v1/assistant/theme/..%2Fsecret.svg",
			"/api/v1/assistant/theme/light-..%2Fsecret.svg",
			"/api/v1/assistant/theme/light-aaa.exe",
			"/api/v1/assistant/theme/other-aaa.svg",
		}
		for _, target := range routeTargets {
			rec := assistantThemeGet(engine, target)
			if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "TOP-SECRET") {
				t.Fatalf("%s returned %d body=%s", target, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("tampered archive is not served and failures are not cached", func(t *testing.T) {
		archivePath := filepath.Join(dir, "moxia-pet.zip")
		bad := append([]byte(nil), archive...)
		bad[len(bad)-1] ^= 0xff
		if err := os.WriteFile(archivePath, bad, 0o600); err != nil {
			t.Fatalf("write tampered archive: %v", err)
		}
		tamperTime := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(archivePath, tamperTime, tamperTime); err != nil {
			t.Fatalf("chtimes tampered: %v", err)
		}
		rec := assistantThemeGet(engine, "/api/v1/assistant/theme/light-aaa.apng")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("tampered status = %d body=%s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "apng-bytes") {
			t.Fatal("tampered archive served cached bytes as if valid")
		}

		if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
			t.Fatalf("restore archive: %v", err)
		}
		restoreTime := time.Now().Add(4 * time.Second)
		if err := os.Chtimes(archivePath, restoreTime, restoreTime); err != nil {
			t.Fatalf("chtimes restored: %v", err)
		}
		rec = assistantThemeGet(engine, "/api/v1/assistant/theme/light-aaa.apng")
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), []byte("apng-bytes")) {
			t.Fatalf("restored status = %d body=%q", rec.Code, rec.Body.Bytes())
		}
	})
}

func TestAssistantThemeServeRejectsUnverifiedStoredArchive(t *testing.T) {
	archive := assistantThemeTestArchive(t,
		assistantThemeTestEntry{name: "light/aaa.apng", data: []byte("apng-bytes")},
	)
	badDigest := append([]byte(nil), archive...)
	badDigest[len(badDigest)-1] ^= 0xff
	cases := []struct {
		name string
		data []byte
	}{
		{name: "size", data: archive[:len(archive)-1]},
		{name: "digest", data: badDigest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, dir := assistantThemeTestStore(t, archive)
			engine := assistantThemeTestEngine(store)
			if err := os.WriteFile(filepath.Join(dir, "moxia-pet.zip"), tc.data, 0o600); err != nil {
				t.Fatalf("write archive: %v", err)
			}
			rec := assistantThemeGet(engine, "/api/v1/assistant/theme/light-aaa.apng")
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "apng-bytes") {
				t.Fatal("unverified archive was served")
			}
			store.cacheMu.RLock()
			cached := len(store.cache)
			store.cacheMu.RUnlock()
			if cached != 0 {
				t.Fatalf("failed read cached %d entries", cached)
			}
		})
	}
}

func TestAssistantThemeServeRejectsOversizedEntry(t *testing.T) {
	maxData := bytes.Repeat([]byte("a"), int(assistantThemeMaxEntryBytes))
	bigData := bytes.Repeat([]byte("b"), int(assistantThemeMaxEntryBytes)+1)
	archive := assistantThemeTestArchive(t,
		assistantThemeTestEntry{name: "light/max.svg", data: maxData},
		assistantThemeTestEntry{name: "light/big.svg", data: bigData},
	)
	store, _ := assistantThemeTestStore(t, archive)
	engine := assistantThemeTestEngine(store)
	if rec := assistantThemePost(engine, archive, "application/zip"); rec.Code != http.StatusOK {
		t.Fatalf("install status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := assistantThemeGet(engine, "/api/v1/assistant/theme/light-max.svg")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), maxData) {
		t.Fatalf("max entry status = %d len=%d", rec.Code, rec.Body.Len())
	}
	rec = assistantThemeGet(engine, "/api/v1/assistant/theme/light-big.svg")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("oversized entry status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "bbbb") {
		t.Fatal("oversized entry leaked body")
	}
	store.cacheMu.RLock()
	_, cached := store.cache["light/big.svg"]
	store.cacheMu.RUnlock()
	if cached {
		t.Fatal("oversized entry must not be cached")
	}
}
