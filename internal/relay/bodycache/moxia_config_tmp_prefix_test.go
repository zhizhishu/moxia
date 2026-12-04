package bodycache

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 临时文件前缀与清理的改名口径（方案 B 车道 A）：
//
//   - 本次构建只写 moxia-images- 前缀的文件；
//   - 启动清理在「前缀就是本次构建的 TmpFilePrefix」时，额外认一个**写死的**旧前缀
//     octopus-images-（那是本程序上一版自己写的），不认任何其他前缀、不做通配；
//   - 环境变量走 MOXIA_IMAGES_BODY_* 主名 + OCTOPUS_ 旧名兼容。

func TestTmpFilePrefixes(t *testing.T) {
	if TmpFilePrefix != "moxia-images-" {
		t.Fatalf("new temp prefix: got %q want moxia-images-", TmpFilePrefix)
	}
	if LegacyTmpFilePrefix != "octopus-images-" {
		t.Fatalf("legacy temp prefix: got %q want octopus-images-", LegacyTmpFilePrefix)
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
	if strings.HasPrefix(base, LegacyTmpFilePrefix) {
		t.Fatalf("new spill files must never use the legacy prefix, got %q", base)
	}
}

func TestCleanupOldTmpFilesRecognisesNarrowOwnedLegacyPrefix(t *testing.T) {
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
	oldLegacy := write(LegacyTmpFilePrefix+"old-legacy", old)
	freshNew := write(TmpFilePrefix+"fresh", time.Now())
	unrelated := write("someone-else-cache", old)
	// 名字只是「像」旧前缀：没有那条横线就不算本程序的产物，必须留着。
	lookalike := write("octopus-imagesX-legacy-lookalike", old)

	if err := CleanupOldTmpFiles(dir, TmpFilePrefix, 24*time.Hour); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	for _, gone := range []string{oldNew, oldLegacy} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s should have been cleaned up", gone)
		}
	}
	for _, kept := range []string{freshNew, unrelated, lookalike} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s must be kept: %v", kept, err)
		}
	}
}

// TestCleanupOldTmpFilesIgnoresLegacyPrefixForForeignCaller 钉住「窄」：只有传进来的
// 前缀就是本次构建的前缀时才认旧前缀；换成别的前缀，旧前缀文件不许被顺手删掉。
func TestCleanupOldTmpFilesIgnoresLegacyPrefixForForeignCaller(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, LegacyTmpFilePrefix+"stale")
	if err := os.WriteFile(legacy, []byte("x"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(legacy, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	if err := CleanupOldTmpFiles(dir, "custom-prefix-", 24*time.Hour); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("a foreign prefix must not sweep the owned legacy prefix: %v", err)
	}
}

func TestBodyCacheEnvPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		for _, suffix := range []string{envBodyMaxMBSuffix, envMemoryThresholdMBSuffix, envTmpDirSuffix, envTmpCleanupHoursSuffix} {
			t.Setenv("MOXIA_"+suffix, "")
			t.Setenv("OCTOPUS_"+suffix, "")
			_ = os.Unsetenv("MOXIA_" + suffix)
			_ = os.Unsetenv("OCTOPUS_" + suffix)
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

	t.Run("primary wins and legacy still works", func(t *testing.T) {
		clear(t)
		t.Setenv("OCTOPUS_"+envBodyMaxMBSuffix, "8")
		t.Setenv("MOXIA_"+envBodyMaxMBSuffix, "4")
		if got := BodyMaxBytesFromEnv(); got != 4*bytesPerMB {
			t.Fatalf("primary body max must win, got %d", got)
		}
		t.Setenv("OCTOPUS_"+envTmpDirSuffix, "/tmp/legacy-cache")
		if got := TmpDirFromEnv(); got != "/tmp/legacy-cache" {
			t.Fatalf("legacy tmp dir must still be honoured, got %q", got)
		}
		t.Setenv("MOXIA_"+envTmpCleanupHoursSuffix, "6")
		if got := TmpCleanupOlderThanFromEnv(); got != 6*time.Hour {
			t.Fatalf("primary cleanup hours must win, got %s", got)
		}
	})

	t.Run("explicit empty primary keeps the default", func(t *testing.T) {
		clear(t)
		t.Setenv("OCTOPUS_"+envBodyMaxMBSuffix, "8")
		t.Setenv("MOXIA_"+envBodyMaxMBSuffix, "")
		if got := BodyMaxBytesFromEnv(); got != DefaultBodyMaxMB*bytesPerMB {
			t.Fatalf("explicit-empty primary must not revive the legacy cap, got %d", got)
		}
	})
}
