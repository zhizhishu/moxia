package logimage

import (
	"os"
	"testing"
)

// 部署期开关的改名口径（方案 B 车道 A）：MOXIA_LOG_IMAGE_* 主名，旧名
// OCTOPUS_LOG_IMAGE_* 兼容；主名「显式设成空」时绝不回落到旧名。

func clearLogImageEnv(t *testing.T) {
	t.Helper()
	// Setenv 注册环境恢复；Unsetenv 区分「不存在」与主名显式为空。
	for _, key := range []string{"MOXIA_" + envDirSuffix, "MOXIA_" + envMaxBytesSuffix, "OCTOPUS_" + envDirSuffix, "OCTOPUS_" + envMaxBytesSuffix} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func TestLogImageDirEnvPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	restore := SetDir("")
	t.Cleanup(restore)
	clearLogImageEnv(t)

	if got := Dir(); got != defaultDir {
		t.Fatalf("neither set: got %q want default %q", got, defaultDir)
	}

	t.Setenv("OCTOPUS_"+envDirSuffix, "/tmp/legacy-img-dir")
	if got := Dir(); got != "/tmp/legacy-img-dir" {
		t.Fatalf("legacy dir must still be honoured, got %q", got)
	}

	t.Setenv("MOXIA_"+envDirSuffix, "/tmp/moxia-img-dir")
	if got := Dir(); got != "/tmp/moxia-img-dir" {
		t.Fatalf("primary dir must win over legacy, got %q", got)
	}

	// Explicit-empty primary = "no override", and it must NOT resurrect the legacy value.
	t.Setenv("MOXIA_"+envDirSuffix, "")
	if got := Dir(); got != defaultDir {
		t.Fatalf("explicit-empty primary must fall back to the default, not the legacy value: got %q", got)
	}
}

func TestLogImageMaxBytesEnvPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	clearLogImageEnv(t)

	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("neither set: got %d want %d", got, DefaultMaxTotalBytes)
	}

	t.Setenv("OCTOPUS_"+envMaxBytesSuffix, "12345")
	if got := MaxTotalBytes(); got != 12345 {
		t.Fatalf("legacy cap must still be honoured, got %d", got)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "54321")
	if got := MaxTotalBytes(); got != 54321 {
		t.Fatalf("primary cap must win over legacy, got %d", got)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "")
	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("explicit-empty primary must fall back to the default, got %d", got)
	}

	t.Setenv("MOXIA_"+envMaxBytesSuffix, "-1")
	if got := MaxTotalBytes(); got != DefaultMaxTotalBytes {
		t.Fatalf("invalid primary must fall back to the default, got %d", got)
	}
}
