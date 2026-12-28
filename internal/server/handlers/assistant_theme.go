package handlers

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// The only accepted assistant theme archive. Size and digest are pinned so an
// admin upload cannot replace the approved package with arbitrary bytes.
const (
	assistantThemeArchiveSize    int64 = 10130801
	assistantThemeArchiveSHA256        = "b0c2f4c4e1465dbd5b8090a239df55e54cdef9e7cfbb109ebfb44d46d4059d9e"
	assistantThemeArchiveName          = "moxia-pet.zip"
	assistantThemeDataDir              = "data"
	assistantThemeMaxEntryBytes  int64 = 160281
	assistantThemeReadBufferSize       = 32 * 1024
)

var (
	errAssistantThemeTooLarge       = errors.New("assistant theme archive too large")
	errAssistantThemeSizeMismatch   = errors.New("assistant theme archive size mismatch")
	errAssistantThemeDigestMismatch = errors.New("assistant theme archive digest mismatch")
	errAssistantThemeReadFailed     = errors.New("assistant theme archive read failed")
	errAssistantThemeInvalidName    = errors.New("invalid assistant theme name")
	errAssistantThemeNotInstalled   = errors.New("assistant theme not installed")
	errAssistantThemeEntryNotFound  = errors.New("assistant theme asset not found")
	errAssistantThemeInvalidArchive = errors.New("assistant theme archive is invalid")
)

// assistantThemeStore keeps the verified archive at <dir>/moxia-pet.zip and lazily
// caches extracted entries in memory. Cache entries are keyed by file identity so
// a replaced or tampered archive is re-verified; failed loads are never cached.
type assistantThemeStore struct {
	dir            string
	expectedSize   int64
	expectedSHA256 string
	maxEntryBytes  int64

	installMu sync.Mutex
	loadMu    sync.Mutex

	cacheMu   sync.RWMutex
	cache     map[string][]byte
	cacheFile os.FileInfo
}

var assistantThemeDefaultStore = newAssistantThemeStore(
	assistantThemeDataDir,
	assistantThemeArchiveSize,
	assistantThemeArchiveSHA256,
)

func newAssistantThemeStore(dir string, expectedSize int64, expectedSHA256 string) *assistantThemeStore {
	return &assistantThemeStore{
		dir:            dir,
		expectedSize:   expectedSize,
		expectedSHA256: strings.ToLower(strings.TrimSpace(expectedSHA256)),
		maxEntryBytes:  assistantThemeMaxEntryBytes,
		cache:          make(map[string][]byte),
	}
}

func (s *assistantThemeStore) archivePath() string {
	return filepath.Join(s.dir, assistantThemeArchiveName)
}

// installAssistantTheme and serveAssistantTheme are mounted by the router with
// Auth + AdminOnly as POST /api/v1/assistant/theme and GET /api/v1/assistant/theme/:name.
func installAssistantTheme(c *gin.Context) {
	installAssistantThemeWithStore(c, assistantThemeDefaultStore)
}

func installAssistantThemeWithStore(c *gin.Context, store *assistantThemeStore) {
	c.Header("Cache-Control", "no-store")
	if !assistantThemeContentTypeOK(c.GetHeader("Content-Type")) {
		resp.Error(c, http.StatusUnsupportedMediaType, "content type must be application/zip")
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, store.expectedSize+1)
	err := store.install(body, c.Request.ContentLength)
	switch {
	case err == nil:
		resp.Success(c, gin.H{"installed": true})
	case errors.Is(err, errAssistantThemeTooLarge):
		resp.Error(c, http.StatusRequestEntityTooLarge, "assistant theme archive too large")
	case errors.Is(err, errAssistantThemeSizeMismatch):
		resp.Error(c, http.StatusBadRequest, "assistant theme archive size mismatch")
	case errors.Is(err, errAssistantThemeDigestMismatch):
		resp.Error(c, http.StatusBadRequest, "assistant theme archive digest mismatch")
	case errors.Is(err, errAssistantThemeReadFailed):
		resp.Error(c, http.StatusBadRequest, "failed to read assistant theme archive")
	default:
		resp.Error(c, http.StatusInternalServerError, resp.ErrInternalServer)
	}
}

func serveAssistantTheme(c *gin.Context) {
	serveAssistantThemeWithStore(c, assistantThemeDefaultStore)
}

func serveAssistantThemeWithStore(c *gin.Context, store *assistantThemeStore) {
	c.Header("Cache-Control", "no-store")
	data, mimeType, err := store.serve(c.Param("name"))
	if err != nil {
		switch {
		case errors.Is(err, errAssistantThemeInvalidName):
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		case errors.Is(err, errAssistantThemeNotInstalled):
			resp.Error(c, http.StatusNotFound, "assistant theme not installed")
		case errors.Is(err, errAssistantThemeEntryNotFound):
			resp.Error(c, http.StatusNotFound, "assistant theme asset not found")
		case errors.Is(err, errAssistantThemeInvalidArchive):
			resp.Error(c, http.StatusInternalServerError, "assistant theme archive is invalid")
		default:
			resp.Error(c, http.StatusInternalServerError, resp.ErrInternalServer)
		}
		return
	}
	// Keep private theme assets uncacheable and isolated to the admin origin; SVG is
	// served with a sandbox CSP so opening it directly cannot run scripts.
	h := c.Writer.Header()
	h.Set("Content-Type", mimeType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if mimeType == "image/svg+xml" {
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	}
	c.Data(http.StatusOK, mimeType, data)
}

// Raw application/zip is required when Content-Type is present; an empty header is
// tolerated because the exact size + SHA-256 check is the authoritative gate.
func assistantThemeContentTypeOK(value string) bool {
	if strings.TrimSpace(value) == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && strings.EqualFold(mediaType, "application/zip")
}

// install streams the request into a bounded temp file, verifies size and digest,
// and atomically replaces the archive only after every check passes.
func (s *assistantThemeStore) install(body io.Reader, contentLength int64) error {
	if contentLength > s.expectedSize {
		return errAssistantThemeTooLarge
	}
	if contentLength >= 0 && contentLength != s.expectedSize {
		return errAssistantThemeSizeMismatch
	}
	s.installMu.Lock()
	defer s.installMu.Unlock()

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "moxia-pet-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	finalPath := s.archivePath()
	committed := false
	defer func() {
		if committed {
			return
		}
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	hasher := sha256.New()
	buf := make([]byte, assistantThemeReadBufferSize)
	written, err := io.CopyBuffer(io.MultiWriter(tmp, hasher), assistantThemeBodyReader{r: body}, buf)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) || written > s.expectedSize {
			return errAssistantThemeTooLarge
		}
		if errors.Is(err, errAssistantThemeReadFailed) {
			return errAssistantThemeReadFailed
		}
		return err
	}
	if written > s.expectedSize {
		return errAssistantThemeTooLarge
	}
	if written != s.expectedSize {
		return errAssistantThemeSizeMismatch
	}
	if !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), s.expectedSHA256) {
		return errAssistantThemeDigestMismatch
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return err
	}
	committed = true
	s.invalidateCache()
	return nil
}

type assistantThemeBodyReader struct {
	r io.Reader
}

func (b assistantThemeBodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == nil || err == io.EOF {
		return n, err
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return n, err
	}
	return n, fmt.Errorf("%w: %v", errAssistantThemeReadFailed, err)
}

func (s *assistantThemeStore) invalidateCache() {
	s.cacheMu.Lock()
	s.cache = make(map[string][]byte)
	s.cacheFile = nil
	s.cacheMu.Unlock()
}

func (s *assistantThemeStore) serve(name string) ([]byte, string, error) {
	entry, mimeType, ok := assistantThemeEntryForName(name)
	if !ok {
		return nil, "", errAssistantThemeInvalidName
	}
	fi, err := os.Stat(s.archivePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", errAssistantThemeNotInstalled
		}
		return nil, "", err
	}
	if data, ok := s.cachedEntry(entry, fi); ok {
		return data, mimeType, nil
	}
	return s.loadEntry(entry, mimeType)
}

func (s *assistantThemeStore) cachedEntry(entry string, fi os.FileInfo) ([]byte, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	if !assistantThemeSameFile(s.cacheFile, fi) {
		return nil, false
	}
	data, ok := s.cache[entry]
	return data, ok
}

func assistantThemeSameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (s *assistantThemeStore) loadEntry(entry, mimeType string) ([]byte, string, error) {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	fi, err := os.Stat(s.archivePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", errAssistantThemeNotInstalled
		}
		return nil, "", err
	}
	if data, ok := s.cachedEntry(entry, fi); ok {
		return data, mimeType, nil
	}
	data, loadedInfo, err := s.readEntry(entry)
	if err != nil {
		return nil, "", err
	}
	s.cacheMu.Lock()
	if !assistantThemeSameFile(s.cacheFile, loadedInfo) {
		s.cache = make(map[string][]byte)
		s.cacheFile = loadedInfo
	}
	s.cache[entry] = data
	s.cacheMu.Unlock()
	return data, mimeType, nil
}

func (s *assistantThemeStore) readEntry(entry string) ([]byte, os.FileInfo, error) {
	f, err := os.Open(s.archivePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, errAssistantThemeNotInstalled
		}
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != s.expectedSize {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	hasher := sha256.New()
	buf := make([]byte, assistantThemeReadBufferSize)
	n, err := io.CopyBuffer(hasher, f, buf)
	if err != nil {
		return nil, nil, err
	}
	if n != s.expectedSize || !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), s.expectedSHA256) {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	var target *zip.File
	for _, zf := range zr.File {
		if zf.Name != entry {
			continue
		}
		if target != nil {
			return nil, nil, errAssistantThemeInvalidArchive
		}
		target = zf
	}
	if target == nil {
		return nil, nil, errAssistantThemeEntryNotFound
	}
	if target.FileInfo().IsDir() || target.UncompressedSize64 > uint64(s.maxEntryBytes) {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	rc, err := target.Open()
	if err != nil {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, s.maxEntryBytes+1))
	closeErr := rc.Close()
	if readErr != nil || closeErr != nil {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	if int64(len(data)) > s.maxEntryBytes || uint64(len(data)) != target.UncompressedSize64 {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	after, err := f.Stat()
	if err != nil || !assistantThemeSameFile(fi, after) {
		return nil, nil, errAssistantThemeInvalidArchive
	}
	return data, fi, nil
}

// Only light-<stem>.(apng|gif|svg) and dark-<stem>.(apng|gif|svg) map into the
// archive; everything else (including traversal) is rejected before any lookup.
func assistantThemeEntryForName(name string) (string, string, bool) {
	theme, rest, ok := strings.Cut(name, "-")
	if !ok || (theme != "light" && theme != "dark") {
		return "", "", false
	}
	ext := path.Ext(rest)
	stem := strings.TrimSuffix(rest, ext)
	if !assistantThemeStemOK(stem) {
		return "", "", false
	}
	var mimeType string
	switch ext {
	case ".apng":
		mimeType = "image/apng"
	case ".gif":
		mimeType = "image/gif"
	case ".svg":
		mimeType = "image/svg+xml"
	default:
		return "", "", false
	}
	return theme + "/" + stem + ext, mimeType, true
}

func assistantThemeStemOK(stem string) bool {
	if stem == "" {
		return false
	}
	for i := 0; i < len(stem); i++ {
		ch := stem[i]
		alphaNum := ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'
		if i == 0 {
			if !alphaNum {
				return false
			}
			continue
		}
		if !alphaNum && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}
