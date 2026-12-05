package conf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// These tests pin the Moxia env contract (see env.go): MOXIA_<SUFFIX> is the only key
// that is ever read, a PRESENT-but-empty MOXIA_* value is an explicit "unset it", and
// the pre-rename OCTOPUS_* names are ignored outright (no fallback, no notice).

// clearEnv removes the keys for the duration of the test and restores the previous
// state afterwards (t.Setenv cannot express "absent").
func clearEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		key := key
		if value, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { _ = os.Setenv(key, value) })
		}
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
	}
}

func TestLookupEnvNeitherSetAndExplicitEmpty(t *testing.T) {
	const suffix = "TEST_PRIMARY_SUFFIX"
	clearEnv(t, "MOXIA_"+suffix)

	if value, ok := LookupEnv(suffix); ok || value != "" {
		t.Fatalf("unset: got (%q,%v) want (\"\",false)", value, ok)
	}

	t.Setenv("MOXIA_"+suffix, "primary-value")
	if value, ok := LookupEnv(suffix); !ok || value != "primary-value" {
		t.Fatalf("primary set: got (%q,%v) want (\"primary-value\",true)", value, ok)
	}

	// A present-but-empty MOXIA_* value is an explicit "unset it".
	t.Setenv("MOXIA_"+suffix, "")
	value, ok := LookupEnv(suffix)
	if !ok || value != "" {
		t.Fatalf("explicit empty primary must be (\"\",true), got (%q,%v)", value, ok)
	}
	if Env(suffix) != "" {
		t.Fatalf("Env must agree with LookupEnv on explicit-empty, got %q", Env(suffix))
	}
}

func TestEnvOrFallbackAndExplicitEmpty(t *testing.T) {
	const suffix = "TEST_ENV_OR"
	clearEnv(t, "MOXIA_"+suffix)

	if got := EnvOr(suffix, "fallback"); got != "fallback" {
		t.Fatalf("unset must yield the fallback, got %q", got)
	}

	t.Setenv("MOXIA_"+suffix, "value")
	if got := EnvOr(suffix, "fallback"); got != "value" {
		t.Fatalf("present value must win over the fallback, got %q", got)
	}

	// Present-but-empty is a real value: the fallback must not take its place.
	t.Setenv("MOXIA_"+suffix, "")
	if got := EnvOr(suffix, "fallback"); got != "" {
		t.Fatalf("explicit-empty must stay empty, got %q", got)
	}

	// A blank suffix can never resolve, so the fallback applies.
	if got := EnvOr("   ", "fallback"); got != "fallback" {
		t.Fatalf("blank suffix must yield the fallback, got %q", got)
	}
}

func TestEnvSuffixOnlyNormalized(t *testing.T) {
	const suffix = "TEST_SUFFIX_ONLY"
	clearEnv(t, "MOXIA_"+suffix)
	t.Setenv("MOXIA_"+suffix, "value")

	for _, passed := range []string{suffix, strings.ToLower(suffix), " " + suffix + " ", "_" + suffix + "_"} {
		if got := Env(passed); got != "value" {
			t.Fatalf("Env(%q): got %q want value (suffix-only contract)", passed, got)
		}
	}
	if value, ok := LookupEnv("   "); ok || value != "" {
		t.Fatalf("blank suffix must not resolve: got (%q,%v)", value, ok)
	}
}

// TestLegacyOctopusNamesAreIgnored is the pure-blood pin: the pre-rename prefix is no
// longer read at all, so a stale OCTOPUS_* export inside a deployment is inert — it
// neither seeds a value nor produces a deprecation notice.
func TestLegacyOctopusNamesAreIgnored(t *testing.T) {
	const suffix = "TEST_LEGACY_ONLY"
	clearEnv(t, "MOXIA_"+suffix, "OCTOPUS_"+suffix)

	t.Setenv("OCTOPUS_"+suffix, "legacy-value")
	if value, ok := LookupEnv(suffix); ok || value != "" {
		t.Fatalf("legacy-only key must be invisible, got (%q,%v)", value, ok)
	}
	if Env(suffix) != "" {
		t.Fatalf("Env must ignore the legacy key, got %q", Env(suffix))
	}

	// The same holds for a secret-ish switch where reviving the old name used to be
	// the worst case: no MOXIA_DEBUG means not debug, whatever OCTOPUS_DEBUG says.
	clearEnv(t, "MOXIA_DEBUG")
	t.Setenv("OCTOPUS_DEBUG", "true")
	if IsDebug() {
		t.Fatal("legacy OCTOPUS_DEBUG=true must not enable debug mode")
	}
}

func TestIsDebugExplicitEmptyAndExactMatch(t *testing.T) {
	clearEnv(t, "MOXIA_DEBUG")

	if IsDebug() {
		t.Fatal("MOXIA_DEBUG unset: want false")
	}
	t.Setenv("MOXIA_DEBUG", "true")
	if !IsDebug() {
		t.Fatal("MOXIA_DEBUG=true: want true")
	}
	// Same exact-value semantics as before the rename: only "true" is debug.
	t.Setenv("MOXIA_DEBUG", "TRUE")
	if IsDebug() {
		t.Fatal("MOXIA_DEBUG=TRUE: want false (exact match preserved)")
	}
	t.Setenv("MOXIA_DEBUG", "")
	if IsDebug() {
		t.Fatal("MOXIA_DEBUG= (empty): want false")
	}
}

func TestLoadEnvLayerPrimaryAndExplicitEmpty(t *testing.T) {
	writeConfig := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return path
	}
	const fileBody = `{
  "server": {"host": "10.0.0.1", "port": "3051"},
  "database": {"type": "sqlite", "path": "file/data.db"},
  "log": {"level": "info"}
}`
	load := func(t *testing.T, path string) {
		t.Helper()
		viper.Reset()
		t.Cleanup(viper.Reset)
		if err := Load(path); err != nil {
			t.Fatalf("load config: %v", err)
		}
	}

	t.Run("primary overrides file", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "MOXIA_LOG_LEVEL")
		t.Setenv("MOXIA_SERVER_PORT", "5050")
		t.Setenv("MOXIA_LOG_LEVEL", "debug")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 5050 || AppConfig.Log.Level != "debug" {
			t.Fatalf("primary env must override file: port=%d level=%q", AppConfig.Server.Port, AppConfig.Log.Level)
		}
		if AppConfig.Server.Host != "10.0.0.1" || AppConfig.Database.Path != "file/data.db" {
			t.Fatalf("untouched file keys changed: host=%q path=%q", AppConfig.Server.Host, AppConfig.Database.Path)
		}
	})

	t.Run("legacy names are ignored", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "MOXIA_DATABASE_PATH", "OCTOPUS_SERVER_PORT", "OCTOPUS_DATABASE_PATH")
		t.Setenv("OCTOPUS_SERVER_PORT", "6060")
		t.Setenv("OCTOPUS_DATABASE_PATH", "legacy/data.db")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 || AppConfig.Database.Path != "file/data.db" {
			t.Fatalf("legacy env must not override the file: port=%d path=%q", AppConfig.Server.Port, AppConfig.Database.Path)
		}
	})

	t.Run("explicit empty primary keeps file value", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "MOXIA_SERVER_HOST", "OCTOPUS_SERVER_PORT", "OCTOPUS_SERVER_HOST")
		t.Setenv("MOXIA_SERVER_PORT", "")
		t.Setenv("MOXIA_SERVER_HOST", "")
		t.Setenv("OCTOPUS_SERVER_PORT", "6060")
		t.Setenv("OCTOPUS_SERVER_HOST", "192.168.1.1")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 {
			t.Fatalf("explicit-empty MOXIA_SERVER_PORT must keep the file value, got %d", AppConfig.Server.Port)
		}
		if AppConfig.Server.Host != "10.0.0.1" {
			t.Fatalf("explicit-empty MOXIA_SERVER_HOST must keep the file value, got %q", AppConfig.Server.Host)
		}
	})

	t.Run("invalid primary port keeps file value", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT")
		t.Setenv("MOXIA_SERVER_PORT", "not-a-port")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 {
			t.Fatalf("unparsable env port must fall through to the file value, got %d", AppConfig.Server.Port)
		}
	})
}

func TestLoadDefaultsWithoutFileOrEnv(t *testing.T) {
	clearEnv(t, "MOXIA_SERVER_HOST", "MOXIA_SERVER_PORT",
		"MOXIA_DATABASE_TYPE", "MOXIA_DATABASE_PATH")

	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := Load(path); err != nil {
		t.Fatalf("load config: %v", err)
	}
	if AppConfig.Server.Host != "0.0.0.0" || AppConfig.Server.Port != 8080 ||
		AppConfig.Database.Type != "sqlite" || AppConfig.Database.Path != "data/data.db" ||
		AppConfig.Log.Level != "info" {
		t.Fatalf("viper defaults must survive the env layer: %+v", AppConfig)
	}
}
