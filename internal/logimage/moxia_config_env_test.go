package logimage

import (
	"os"
	"testing"
)

// 部署期开关的改名口径（方案 B 车道 A）：只认 MOXIA_LOG_IMAGE_*，改名前的
// OCTOPUS_LOG_IMAGE_* 已不再读取（没有回落，也没有弃用提示）；主名「显式设成空」
// 就是「不要这个覆盖」。

func clearLogImageEnv(t *testing.T) {
	t.Helper()
	// Setenv 注册环境恢复；Unsetenv 区分「不存在」与主名显式为空。
	for _, key := range []string{"MOXIA_" + envDirSuffix, "MOXIA_" + envMaxBytesSuffix, "OCTOPUS_" + envDirSuffix, "OCTOPUS_" + envMaxBytesSuffix} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func TestLogImageDirEnvPrimaryAndExplicitEmpty(t *testing.T) {
	restore := SetDir("")
	t.Cleanup(restore)
	clearLogImageEnv(t)

	if got := Dir(); got != defaultDir {
		t.Fatalf("neither set: got %q want default %q", got, defaultDir)
	}

	t.Setenv("MOXIA_"+envDirSuffix, "/tmp/moxia-img-dir")
	if got := Dir(); got != "/tmp/moxia-img-dir" {
		t.Fatalf("primary dir must be honoured, got %q", got)
	}

	// Explicit-empty primary = "no override".
	t.Setenv("MOXIA_"+envDirSuffix, "")
	if got := Dir(); got != defaultDir {
		t.Fatalf("explicit-empty primary must fall back to the default, got %q", got)
	}

	// The pre-rename key is inert: it must not act as a fallback any more.
	t.Setenv("OCTOPUS_"+envDirSuffix, "/tmp/legacy-img-dir")
	if got := Dir(); got != defaultDir {
		t.Fatalf("legacy dir key must be ignored, got %q", got)
	}
}

func TestLogImageMaxBytesEnvPrimaryAndExplicitEmpty(t *testing.T) {
	clearLogImageEnv(t)

	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("neither set: got %d want %d", got, DefaultMaxTotalBytes)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "54321")
	if got := MaxTotalBytes(); got != 54321 {
		t.Fatalf("primary cap must be honoured, got %d", got)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "")
	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("explicit-empty primary must fall back to the default, got %d", got)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "-1")
	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("invalid primary must fall back to the default, got %d", got)
	}

	// The pre-rename key is inert.
	t.Setenv("OCTOPUS_"+envMaxBytesSuffix, "12345")
	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("legacy cap key must be ignored, got %d", got)
	}
}
