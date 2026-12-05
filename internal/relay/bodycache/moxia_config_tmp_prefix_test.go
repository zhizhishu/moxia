package bodycache

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 临时文件前缀与清理的改名口径（Route B 纯血 Moxia）：
//
//   - 本次构建只写 moxia-images- 前缀的文件；
//   - 启动清理**只认**传进来的那一个 prefix（不做通配、不递归）：上一版 octopus-images-
//     前缀的清理分支已删，旧前缀文件不再有特殊待遇（它就是「别人的文件」）；
//   - 环境变量只有 MOXIA_IMAGES_BODY_* 一套（conf.Env 不再回落到 OCTOPUS_ 旧名）。

func TestTmpFilePrefixes(t *testing.T) {
	if TmpFilePrefix != "moxia-images-" {
		t.Fatalf("new temp prefix: got %q want moxia-images-", TmpFilePrefix)
	}
}

// TestSpillFileUsesMoxiaPrefix 真写一个超过内存阈值的 body，确认落盘文件名用新前缀。
func TestSpillFileUsesMoxiaPrefix(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MOXIA_"+envMemoryThresholdMBSuffix, "1")
	t.Setenv("MOXIA_"+envTmpDirSuffix, dir)
	t.Setenv("MOXIA_"+envBodyMaxMBSuffix, "8")

	payload := strings.Repeat("x", 2<<20)
	bc, err := New(io.NopCloser(strings.NewReader(payload)))
	if err != nil {
		t.Fatalf("new body cache: %v", err)
	}
	defer func() { _ = bc.Close() }()

	if !bc.IsFile() {
		t.Fatal("2MB payload with a 1MB memory threshold must spill to disk")
	}
	base := filepath.Base(bc.TmpPath())
	if !strings.HasPrefix(base, TmpFilePrefix) {
		t.Fatalf("spill file must use the new prefix, got %q", base)
	}
}

// TestCleanupOldTmpFilesOnlySweepsItsOwnPrefix 钉住「窄」：只删名字完全以传进来的 prefix
// 开头的过期文件，其他前缀——包括上一版的 octopus-images-——一概不碰。
func TestCleanupOldTmpFilesOnlySweepsItsOwnPrefix(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)

	write := func(name string, modTime time.Time) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
		return path
	}

	oldNew := write(TmpFilePrefix+"old-new", old)
	freshNew := write(TmpFilePrefix+"fresh", time.Now())
	unrelated := write("someone-else-cache", old)
	// 上一版自己的前缀现在也只是「别人的文件」：没有清理分支，必须留着。
	retiredLegacy := write("octopus-images-old-legacy", old)
	// 名字只是「像」旧前缀（没有那条横线）同样不算本进程的产物。
	lookalike := write("octopus-imagesX-legacy-lookalike", old)

	if err := CleanupOldTmpFiles(dir, TmpFilePrefix, 24*time.Hour); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	if _, err := os.Stat(oldNew); !os.IsNotExist(err) {
		t.Fatalf("%s should have been cleaned up", oldNew)
	}
	for _, kept := range []string{freshNew, unrelated, retiredLegacy, lookalike} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s must be kept: %v", kept, err)
		}
	}
}

// TestCleanupOldTmpFilesRejectsEmptyPrefix 锁住「不猜」：空 prefix 等于「匹配所有文件」，
// 那种清理一次就能把整个 cache 目录清空，必须直接报错。
func TestCleanupOldTmpFilesRejectsEmptyPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := CleanupOldTmpFiles(dir, "  ", time.Hour); err == nil {
		t.Fatal("an empty prefix must be rejected, not treated as a wildcard")
	}
}

func TestBodyCacheEnvDefaultsAndPrimary(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		for _, suffix := range []string{envBodyMaxMBSuffix, envMemoryThresholdMBSuffix, envTmpDirSuffix, envTmpCleanupHoursSuffix} {
			t.Setenv("MOXIA_"+suffix, "")
			_ = os.Unsetenv("MOXIA_" + suffix)
		}
	}

	t.Run("defaults", func(t *testing.T) {
		clear(t)
		if got := BodyMaxBytesFromEnv(); got != DefaultBodyMaxMB*bytesPerMB {
			t.Fatalf("body max: got %d", got)
		}
		if got := MemoryThresholdBytesFromEnv(); got != DefaultMemoryThresholdMB*bytesPerMB {
			t.Fatalf("memory threshold: got %d", got)
		}
		if got := TmpDirFromEnv(); got != DefaultTmpDir {
			t.Fatalf("tmp dir: got %q", got)
		}
		if got := TmpCleanupOlderThanFromEnv(); got != time.Duration(DefaultTmpCleanupHours)*time.Hour {
			t.Fatalf("cleanup age: got %s", got)
		}
	})

	t.Run("moxia names win", func(t *testing.T) {
		clear(t)
		t.Setenv("MOXIA_"+envBodyMaxMBSuffix, "4")
		if got := BodyMaxBytesFromEnv(); got != 4*bytesPerMB {
			t.Fatalf("primary body max must win, got %d", got)
		}
		t.Setenv("MOXIA_"+envTmpDirSuffix, "/tmp/moxia-cache")
		if got := TmpDirFromEnv(); got != "/tmp/moxia-cache" {
			t.Fatalf("tmp dir from env, got %q", got)
		}
		t.Setenv("MOXIA_"+envTmpCleanupHoursSuffix, "6")
		if got := TmpCleanupOlderThanFromEnv(); got != 6*time.Hour {
			t.Fatalf("primary cleanup hours must win, got %s", got)
		}
	})

	t.Run("explicit empty falls back to the default", func(t *testing.T) {
		clear(t)
		t.Setenv("MOXIA_"+envBodyMaxMBSuffix, "")
		if got := BodyMaxBytesFromEnv(); got != DefaultBodyMaxMB*bytesPerMB {
			t.Fatalf("explicit-empty env must mean the built-in default, got %d", got)
		}
	})
}
