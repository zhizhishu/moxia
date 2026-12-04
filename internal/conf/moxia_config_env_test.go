package conf

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// These tests pin the Moxia env contract (see env.go): MOXIA_* first, OCTOPUS_* as a
// deprecated fallback, and a PRESENT-but-empty MOXIA_* value never resurrecting the old
// one. They are deliberately sequential: they swap the deprecation sink and the
// once-per-key memo, both of which are process-global by design.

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

// captureEnvDeprecations swaps the deprecation sink for a buffer and forgets which
// legacy keys were already announced, so each test observes its own notices.
func captureEnvDeprecations(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := envDeprecationOut
	envDeprecationOut = &buf
	t.Cleanup(func() { envDeprecationOut = previous })
	envLegacyWarned.Range(func(key, _ any) bool {
		envLegacyWarned.Delete(key)
		return true
	})
	return &buf
}

func TestLookupEnvPrimaryLegacyNeitherAndExplicitEmpty(t *testing.T) {
	const suffix = "TEST_PRIMARY_SUFFIX"
	clearEnv(t, "MOXIA_"+suffix, "OCTOPUS_"+suffix)
	notices := captureEnvDeprecations(t)

	if value, ok := LookupEnv(suffix); ok || value != "" {
		t.Fatalf("neither set: got (%q,%v) want (\"\",false)", value, ok)
	}
	if notices.Len() != 0 {
		t.Fatalf("no legacy key was used, want no deprecation notice, got %q", notices.String())
	}

	t.Setenv("OCTOPUS_"+suffix, "legacy-value")
	if value, ok := LookupEnv(suffix); !ok || value != "legacy-value" {
		t.Fatalf("legacy only: got (%q,%v) want (\"legacy-value\",true)", value, ok)
	}
	if !strings.Contains(notices.String(), "OCTOPUS_"+suffix) {
		t.Fatalf("legacy fallback must announce the old key, got %q", notices.String())
	}

	t.Setenv("MOXIA_"+suffix, "primary-value")
	if value, ok := LookupEnv(suffix); !ok || value != "primary-value" {
		t.Fatalf("primary wins: got (%q,%v) want (\"primary-value\",true)", value, ok)
	}

	// A present-but-empty MOXIA_* value is an explicit "unset it", not "fall back".
	t.Setenv("MOXIA_"+suffix, "")
	value, ok := LookupEnv(suffix)
	if !ok || value != "" {
		t.Fatalf("explicit empty primary must not revive the legacy value, got (%q,%v)", value, ok)
	}
	if Env(suffix) != "" {
		t.Fatalf("Env must agree with LookupEnv on explicit-empty, got %q", Env(suffix))
	}
}

func TestEnvSuffixOnlyNormalized(t *testing.T) {
	const suffix = "TEST_SUFFIX_ONLY"
	clearEnv(t, "MOXIA_"+suffix, "OCTOPUS_"+suffix)
	captureEnvDeprecations(t)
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

func TestEnvDeprecationNoticeOncePerKeyAndValueFree(t *testing.T) {
	const primary, legacy = "MOXIA_TEST_SECRET_TOKEN", "OCTOPUS_TEST_SECRET_TOKEN"
	clearEnv(t, primary, legacy)
	notices := captureEnvDeprecations(t)
	t.Setenv(legacy, "s3cret-do-not-log")

	for i := 0; i < 3; i++ {
		if value, ok := LookupEnv("TEST_SECRET_TOKEN"); !ok || value != "s3cret-do-not-log" {
			t.Fatalf("call %d: got (%q,%v)", i, value, ok)
		}
	}

	lines := strings.Split(strings.TrimSpace(notices.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want exactly one deprecation notice per legacy key, got %d: %q", len(lines), notices.String())
	}
	if !strings.Contains(lines[0], legacy) || !strings.Contains(lines[0], primary) {
		t.Fatalf("notice must name both variables, got %q", lines[0])
	}
	if strings.Contains(notices.String(), "s3cret-do-not-log") {
		t.Fatalf("notice must never print the value, got %q", notices.String())
	}

	// A different legacy key gets its own single notice.
	clearEnv(t, "MOXIA_TEST_OTHER_TOKEN", "OCTOPUS_TEST_OTHER_TOKEN")
	t.Setenv("OCTOPUS_TEST_OTHER_TOKEN", "other")
	_, _ = LookupEnv("TEST_OTHER_TOKEN")
	_, _ = LookupEnv("TEST_OTHER_TOKEN")
	if got := len(strings.Split(strings.TrimSpace(notices.String()), "\n")); got != 2 {
		t.Fatalf("want 2 notices for 2 legacy keys, got %d: %q", got, notices.String())
	}
}

func TestIsDebugPrimaryLegacyAndExplicitEmpty(t *testing.T) {
	clearEnv(t, "MOXIA_DEBUG", "OCTOPUS_DEBUG")
	captureEnvDeprecations(t)

	if IsDebug() {
		t.Fatal("neither MOXIA_DEBUG nor OCTOPUS_DEBUG set: want false")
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
	clearEnv(t, "MOXIA_DEBUG")
	t.Setenv("OCTOPUS_DEBUG", "true")
	if !IsDebug() {
		t.Fatal("legacy OCTOPUS_DEBUG=true: want true")
	}
	// Explicit-empty primary must not revive the legacy secret-ish switch.
	t.Setenv("MOXIA_DEBUG", "")
	if IsDebug() {
		t.Fatal("MOXIA_DEBUG= (empty) + OCTOPUS_DEBUG=true: want false, legacy must not be revived")
	}
}

func TestLoadEnvLayerPrimaryLegacyAndExplicitEmpty(t *testing.T) {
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
		clearEnv(t, "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT", "MOXIA_LOG_LEVEL", "OCTOPUS_LOG_LEVEL")
		captureEnvDeprecations(t)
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

	t.Run("legacy still overrides file", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT", "MOXIA_DATABASE_PATH", "OCTOPUS_DATABASE_PATH")
		captureEnvDeprecations(t)
		t.Setenv("OCTOPUS_SERVER_PORT", "6060")
		t.Setenv("OCTOPUS_DATABASE_PATH", "legacy/data.db")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 6060 || AppConfig.Database.Path != "legacy/data.db" {
			t.Fatalf("legacy env must still override file: port=%d path=%q", AppConfig.Server.Port, AppConfig.Database.Path)
		}
	})

	t.Run("explicit empty primary keeps file value", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT", "MOXIA_SERVER_HOST", "OCTOPUS_SERVER_HOST")
		notices := captureEnvDeprecations(t)
		t.Setenv("MOXIA_SERVER_PORT", "")
		t.Setenv("OCTOPUS_SERVER_PORT", "6060")
		t.Setenv("MOXIA_SERVER_HOST", "")
		t.Setenv("OCTOPUS_SERVER_HOST", "192.168.1.1")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 {
			t.Fatalf("explicit-empty MOXIA_SERVER_PORT must not revive OCTOPUS_SERVER_PORT, got %d", AppConfig.Server.Port)
		}
		if AppConfig.Server.Host != "10.0.0.1" {
			t.Fatalf("explicit-empty MOXIA_SERVER_HOST must not revive OCTOPUS_SERVER_HOST, got %q", AppConfig.Server.Host)
		}
		// Primary selected means the legacy names were never read at all.
		if strings.Contains(notices.String(), "OCTOPUS_SERVER_PORT") || strings.Contains(notices.String(), "OCTOPUS_SERVER_HOST") {
			t.Fatalf("explicit-empty primary must not consult the legacy names, got %q", notices.String())
		}
	})

	t.Run("legacy-only empty value keeps the file value", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT")
		notices := captureEnvDeprecations(t)
		// Legacy-only deployments keep the old semantics: an empty env value is "not set",
		// so the config file / default wins — but the deprecated name WAS consulted.
		t.Setenv("OCTOPUS_SERVER_PORT", "")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 {
			t.Fatalf("legacy-only empty port must keep the file value, got %d", AppConfig.Server.Port)
		}
		if !strings.Contains(notices.String(), "OCTOPUS_SERVER_PORT") {
			t.Fatalf("a consulted legacy key must announce itself, got %q", notices.String())
		}
	})

	t.Run("invalid primary port keeps file value", func(t *testing.T) {
		clearEnv(t, "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT")
		captureEnvDeprecations(t)
		t.Setenv("MOXIA_SERVER_PORT", "not-a-port")
		load(t, writeConfig(t, fileBody))
		if AppConfig.Server.Port != 3051 {
			t.Fatalf("unparsable env port must fall through to the file value, got %d", AppConfig.Server.Port)
		}
	})
}

func TestExplicitEmptyPrimaryIsSelectedWithoutLegacyFallback(t *testing.T) {
	const suffix = "TEST_SELECTED_PRIMARY"
	clearEnv(t, "MOXIA_"+suffix, "OCTOPUS_"+suffix)
	notices := captureEnvDeprecations(t)

	t.Setenv("OCTOPUS_"+suffix, "legacy-value")
	t.Setenv("MOXIA_"+suffix, "")

	value, ok := LookupEnv(suffix)
	if !ok || value != "" {
		t.Fatalf("explicit-empty primary must be the selected value, got (%q,%v)", value, ok)
	}
	// "Selected" means the legacy name was never even read: no deprecation notice.
	if notices.Len() != 0 {
		t.Fatalf("explicit-empty primary must not consult the legacy name, got notice %q", notices.String())
	}
}

func TestLoadDefaultsWithoutFileOrEnv(t *testing.T) {
	clearEnv(t, "MOXIA_SERVER_HOST", "OCTOPUS_SERVER_HOST", "MOXIA_SERVER_PORT", "OCTOPUS_SERVER_PORT",
		"MOXIA_DATABASE_TYPE", "OCTOPUS_DATABASE_TYPE", "MOXIA_DATABASE_PATH", "OCTOPUS_DATABASE_PATH")
	captureEnvDeprecations(t)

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
