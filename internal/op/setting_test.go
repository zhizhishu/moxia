package op

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func setupSettingTest(t *testing.T) context.Context {
	t.Helper()

	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	return context.Background()
}

// assertSettingConverges seeds ONE exact legacy value, refreshes the cache, and pins that both
// the cache (what SettingList shows and the relay reads) and the DB row hold want — a DB-only
// rewrite would re-surface on restart, a cache-only one would never persist.
func assertSettingConverges(t *testing.T, ctx context.Context, key model.SettingKey, legacy, want string) {
	t.Helper()

	if err := db.GetDB().WithContext(ctx).Create(&model.Setting{Key: key, Value: legacy}).Error; err != nil {
		t.Fatalf("seed %s = %q: %v", key, legacy, err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh setting cache: %v", err)
	}
	cached, err := SettingGetString(key)
	if err != nil {
		t.Fatalf("get cached %s: %v", key, err)
	}
	if cached != want {
		t.Fatalf("cached %s = %q, want %q", key, cached, want)
	}
	var persisted model.Setting
	if err := db.GetDB().WithContext(ctx).First(&persisted, "key = ?", key).Error; err != nil {
		t.Fatalf("load persisted %s: %v", key, err)
	}
	if persisted.Value != want {
		t.Fatalf("persisted %s = %q, want %q", key, persisted.Value, want)
	}
}

// TestSettingRefreshCacheUpgradesLegacyShippedDefaults walks EVERY Claude/Codex header default
// that was ever shipped plus the timeout defaults: a product default replaced without a matching
// entry in settingLegacyDefaultUpgrades leaves installed deployments pinned to it forever (which
// is how codex 0.156.1 and claude 2.1.296 got stranded). Each row is one previously separate test.
func TestSettingRefreshCacheUpgradesLegacyShippedDefaults(t *testing.T) {
	cases := []struct {
		name   string
		key    model.SettingKey
		legacy string
		want   string
	}{
		{"claude UA 2.1.168", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent2168, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.126", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent2126, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.178", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent2178, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.198", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent2198, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.212", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21212, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.281", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21281, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.294", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21294, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.296", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21296, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.301", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21301, model.DefaultClaudeHeaderUserAgent},
		{"claude UA 2.1.337", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21337, model.DefaultClaudeHeaderUserAgent},
		{"claude package 0.81.0", model.SettingKeyClaudeHeaderPackage, model.LegacyDefaultClaudeHeaderPackage0810, model.DefaultClaudeHeaderPackageVersion},
		{"claude package 0.94.0", model.SettingKeyClaudeHeaderPackage, model.LegacyDefaultClaudeHeaderPackage0940, model.DefaultClaudeHeaderPackageVersion},
		{"claude package 0.112.1", model.SettingKeyClaudeHeaderPackage, model.LegacyDefaultClaudeHeaderPackage01121, model.DefaultClaudeHeaderPackageVersion},
		{"claude runtime v24.3.0", model.SettingKeyClaudeHeaderRuntime, model.LegacyDefaultClaudeHeaderRuntimeV2430, model.DefaultClaudeHeaderRuntimeVersion},
		{"claude runtime v26.3.0", model.SettingKeyClaudeHeaderRuntime, model.LegacyDefaultClaudeHeaderRuntimeV2630, model.DefaultClaudeHeaderRuntimeVersion},
		{"claude OS Windows", model.SettingKeyClaudeHeaderOS, model.LegacyDefaultClaudeHeaderOSWindows, model.DefaultClaudeHeaderOS},
		{"codex UA exec 0.133.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgent0133, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.114.0 macOS", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0114, model.DefaultCodexHeaderUserAgent},
		{"codex UA exec 0.132.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgent0132, model.DefaultCodexHeaderUserAgent},
		{"codex UA exec 0.142.5 windows", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentExec0142Win, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.142.5", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0142, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.144.1", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0144, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.145.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0145, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.156.1", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0156, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.163.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0163, model.DefaultCodexHeaderUserAgent},
		{"codex UA cli_rs 0.174.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0174, model.DefaultCodexHeaderUserAgent},
		{"codex UA exec 0.161.0", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentExec0161, model.DefaultCodexHeaderUserAgent},
		{"codex beta multi_agent", model.SettingKeyCodexHeaderBetaFeatures, model.LegacyDefaultCodexHeaderBetaFeaturesMultiAgent, model.DefaultCodexHeaderBetaFeatures},
		{"codex beta terminal_resize_reflow", model.SettingKeyCodexHeaderBetaFeatures, model.LegacyDefaultCodexHeaderBetaFeaturesTerminalResizeReflow, model.DefaultCodexHeaderBetaFeatures},
		{"stream data timeout 180", model.SettingKeyRelayStreamDataTimeoutSec, model.LegacyDefaultRelayStreamDataIntervalTimeoutSeconds, model.DefaultRelayStreamDataIntervalTimeoutSeconds},
		{"stream data timeout 900", model.SettingKeyRelayStreamDataTimeoutSec, model.LegacyDefaultRelayStreamDataIntervalTimeoutSeconds900, model.DefaultRelayStreamDataIntervalTimeoutSeconds},
		{"first token timeout 0", model.SettingKeyFirstTokenTimeOutDefault, model.LegacyDefaultFirstTokenTimeOutSeconds, model.DefaultFirstTokenTimeOutSeconds},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertSettingConverges(t, setupSettingTest(t), tc.key, tc.legacy, tc.want)
		})
	}
}

// TestSettingLegacyUpgradeTableIsExact pins the 2026-12 identity hops against LITERALS on
// both ends: the legacy constant must be the exact string that shipped (a typo means the lookup
// silently misses and every installed deployment keeps the stale fingerprint) and the map target
// must be the literal new default (so a wrong model constant cannot self-certify).
func TestSettingLegacyUpgradeTableIsExact(t *testing.T) {
	const (
		wantClaudeUA = "claude-cli/2.1.358 (external, sdk-cli)"
		wantClaudeRT = "v26.12.1"
		wantCodexUA  = "codex_cli_rs/0.180.0 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.180.0)"
	)
	for _, tc := range []struct {
		key    model.SettingKey
		legacy string
		old    string
		want   string
	}{
		{model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21301, "claude-cli/2.1.301 (external, sdk-cli)", wantClaudeUA},
		{model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21337, "claude-cli/2.1.337 (external, sdk-cli)", wantClaudeUA},
		{model.SettingKeyClaudeHeaderRuntime, model.LegacyDefaultClaudeHeaderRuntimeV2630, "v26.3.0", wantClaudeRT},
		{model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0163, "codex_cli_rs/0.163.0 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.163.0)", wantCodexUA},
		{model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0174, "codex_cli_rs/0.174.0 (Ubuntu 24.04.1; x86_64) unknown (codex_cli_rs; 0.174.0)", wantCodexUA},
	} {
		if tc.legacy != tc.old {
			t.Fatalf("%s legacy constant = %q, want the shipped literal %q", tc.key, tc.legacy, tc.old)
		}
		if got := settingLegacyDefaultUpgrades[tc.key][tc.old]; got != tc.want {
			t.Fatalf("%s upgrade of %q = %q, want %q", tc.key, tc.old, got, tc.want)
		}
	}
	// The composed defaults must equal those literals, and the parts the identity keeps must stay put.
	if model.DefaultClaudeHeaderUserAgent != wantClaudeUA || model.DefaultClaudeHeaderRuntimeVersion != wantClaudeRT ||
		model.DefaultCodexHeaderUserAgent != wantCodexUA {
		t.Fatalf("built defaults = %q / %q / %q, want %q / %q / %q", model.DefaultClaudeHeaderUserAgent,
			model.DefaultClaudeHeaderRuntimeVersion, model.DefaultCodexHeaderUserAgent, wantClaudeUA, wantClaudeRT, wantCodexUA)
	}
	if model.DefaultClaudeHeaderPackageVersion != "0.128.0" || model.DefaultCodexOriginator != "codex_cli_rs" ||
		model.DefaultCodexHeaderBetaFeatures != "remote_compaction_v2" {
		t.Fatalf("package/originator/beta drifted: %q / %q / %q", model.DefaultClaudeHeaderPackageVersion,
			model.DefaultCodexOriginator, model.DefaultCodexHeaderBetaFeatures)
	}
}

// TestSettingRefreshCacheKeepsCustomValues is the other half of the rule: the upgrade map rewrites
// an EXACT known product default only, so an operator value — including one built as old default +
// admin suffix, which a prefix/contains match would eat — survives a refresh in cache AND DB.
func TestSettingRefreshCacheKeepsCustomValues(t *testing.T) {
	cases := []struct {
		name  string
		key   model.SettingKey
		value string
	}{
		{"claude UA", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21301 + " custom-admin-value"},
		{"claude UA 337", model.SettingKeyClaudeHeaderUserAgent, model.LegacyDefaultClaudeHeaderUserAgent21337 + " custom-admin-value"},
		{"claude runtime", model.SettingKeyClaudeHeaderRuntime, model.LegacyDefaultClaudeHeaderRuntimeV2630 + "-custom"},
		{"codex UA", model.SettingKeyCodexHeaderUserAgent, model.LegacyDefaultCodexHeaderUserAgentCliRs0163 + " custom-admin-value"},
		{"stream data timeout", model.SettingKeyRelayStreamDataTimeoutSec, "240"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupSettingTest(t)
			if err := db.GetDB().WithContext(ctx).Create(&model.Setting{Key: tc.key, Value: tc.value}).Error; err != nil {
				t.Fatalf("seed custom %s: %v", tc.key, err)
			}
			if err := settingRefreshCache(ctx); err != nil {
				t.Fatalf("refresh setting cache: %v", err)
			}
			cached, err := SettingGetString(tc.key)
			if err != nil || cached != tc.value {
				t.Fatalf("cached %s = %q, %v; want the custom value %q", tc.key, cached, err, tc.value)
			}
			var persisted model.Setting
			if err := db.GetDB().WithContext(ctx).First(&persisted, "key = ?", tc.key).Error; err != nil {
				t.Fatalf("load persisted %s: %v", tc.key, err)
			}
			if persisted.Value != tc.value {
				t.Fatalf("persisted %s = %q, want the custom value %q", tc.key, persisted.Value, tc.value)
			}
		})
	}
}

// TestSettingRefreshCacheKeepsArbitraryAdminCodexUA pins that an administrator value matching
// NO historical product default survives the legacy upgrade map in both cache and DB.
func TestSettingRefreshCacheKeepsArbitraryAdminCodexUA(t *testing.T) {
	ctx := setupSettingTest(t)
	const customUA = "codex_cli_rs/9.9.9 (CustomOS 1.0; arm64) custom-term (codex_cli_rs; 9.9.9)"
	if err := db.GetDB().WithContext(ctx).Create(&model.Setting{Key: model.SettingKeyCodexHeaderUserAgent, Value: customUA}).Error; err != nil {
		t.Fatalf("seed custom codex UA: %v", err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh setting cache: %v", err)
	}
	cached, err := SettingGetString(model.SettingKeyCodexHeaderUserAgent)
	if err != nil || cached != customUA {
		t.Fatalf("cached codex UA = %q, %v; want custom %q", cached, err, customUA)
	}
	var persisted model.Setting
	if err := db.GetDB().WithContext(ctx).First(&persisted, "key = ?", model.SettingKeyCodexHeaderUserAgent).Error; err != nil {
		t.Fatalf("load persisted codex UA: %v", err)
	}
	if persisted.Value != customUA {
		t.Fatalf("persisted codex UA = %q, want custom %q", persisted.Value, customUA)
	}
}

func assertRouteModeSetting(t *testing.T, wantDB, wantCache string) {
	t.Helper()
	cached, err := SettingGetString(model.SettingKeyRouteModeOverride)
	if err != nil || cached != wantCache {
		t.Fatalf("cached route mode = %q, %v; want %q", cached, err, wantCache)
	}
	var persisted model.Setting
	if err := db.GetDB().First(&persisted, "key = ?", model.SettingKeyRouteModeOverride).Error; err != nil {
		t.Fatalf("load persisted route mode: %v", err)
	}
	if persisted.Value != wantDB {
		t.Fatalf("persisted route mode = %q, want %q", persisted.Value, wantDB)
	}
}

func TestSettingRefreshCacheNormalizesRouteModeOverride(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		missing         bool
	}{
		{name: "new database", missing: true, want: "fill_first"},
		{name: "legacy empty", want: "fill_first"},
		{name: "legacy blank", raw: " \t ", want: "fill_first"},
		{name: "legacy unknown", raw: "smart", want: "fill_first"},
		{name: "spread", raw: "spread", want: "spread"},
		{name: "canonical spread", raw: " SPREAD ", want: "spread"},
		{name: "fill first", raw: "fill_first", want: "fill_first"},
		{name: "canonical fill first", raw: " Fill_First ", want: "fill_first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupSettingTest(t)
			if !tc.missing {
				if err := db.GetDB().Create(&model.Setting{Key: model.SettingKeyRouteModeOverride, Value: tc.raw}).Error; err != nil {
					t.Fatalf("seed route mode: %v", err)
				}
			}
			if err := settingRefreshCache(ctx); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			assertRouteModeSetting(t, tc.want, tc.want)

			// A second refresh must not issue even an idempotent UPDATE.
			const callback = "test:reject_repeated_route_update"
			if err := db.GetDB().Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
				tx.AddError(errors.New("unexpected update after normalization"))
			}); err != nil {
				t.Fatal(err)
			}
			defer db.GetDB().Callback().Update().Remove(callback)
			if err := settingRefreshCache(ctx); err != nil {
				t.Fatalf("idempotent refresh: %v", err)
			}
			assertRouteModeSetting(t, tc.want, tc.want)
		})
	}
}

func TestSettingSetRouteModeOverrideCanonicalAndRejectsUnknown(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, want string }{
		{raw: " SPREAD ", want: "spread"},
		{raw: "", want: "fill_first"},
		{raw: "spread", want: "spread"},
		{raw: " \t ", want: "fill_first"},
		{raw: " Fill_First ", want: "fill_first"},
	} {
		if err := SettingSetString(model.SettingKeyRouteModeOverride, tc.raw); err != nil {
			t.Fatalf("set %q: %v", tc.raw, err)
		}
		assertRouteModeSetting(t, tc.want, tc.want)
	}
	for _, raw := range []string{"smart", "round_robin"} {
		if err := SettingSetString(model.SettingKeyRouteModeOverride, raw); err == nil {
			t.Fatalf("unknown mode %q accepted", raw)
		}
		assertRouteModeSetting(t, "fill_first", "fill_first")
	}
}

func TestSettingRouteModeWriteFailurePreservesCache(t *testing.T) {
	ctx := setupSettingTest(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := SettingSetString(model.SettingKeyRouteModeOverride, "spread"); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&model.Setting{Key: model.SettingKeyRouteModeOverride}).Update("value", "legacy-invalid").Error; err != nil {
		t.Fatal(err)
	}
	const callback = "test:reject_route_mode_write"
	if err := db.GetDB().Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		tx.AddError(errors.New("injected setting write failure"))
	}); err != nil {
		t.Fatal(err)
	}
	defer db.GetDB().Callback().Update().Remove(callback)

	if err := settingRefreshCache(ctx); err == nil {
		t.Fatal("normalization must fail when its database write fails")
	}
	assertRouteModeSetting(t, "legacy-invalid", "spread")
	if err := SettingSetString(model.SettingKeyRouteModeOverride, ""); err == nil {
		t.Fatal("setter must fail when its database write fails")
	}
	assertRouteModeSetting(t, "legacy-invalid", "spread")
	for i := 0; i < 2; i++ {
		if _, err := SettingList(ctx); err != nil {
			t.Fatal(err)
		}
		assertRouteModeSetting(t, "legacy-invalid", "spread")
	}
}

// TestCodexDefaultIdentityIsRustCLI guards the project rule that the default Codex identity
// is codex_cli_rs: an upstream pairs the UA's leading token against the Originator, so a
// default in the codex_exec family silently downgrades every deployment to that identity.
func TestCodexDefaultIdentityIsRustCLI(t *testing.T) {
	const wantPrefix = "codex_cli_rs/"
	if !strings.HasPrefix(model.DefaultCodexHeaderUserAgent, wantPrefix) {
		t.Fatalf("default codex UA must start with %q, got %q",
			wantPrefix, model.DefaultCodexHeaderUserAgent)
	}
	// The trailing product token must agree with the leading one; an asymmetric pair
	// (exec head + rs tail, or the reverse) is the exact tell the rule exists to avoid.
	if !strings.Contains(model.DefaultCodexHeaderUserAgent, "(codex_cli_rs;") {
		t.Fatalf("default codex UA tail must also be codex_cli_rs, got %q",
			model.DefaultCodexHeaderUserAgent)
	}
}
