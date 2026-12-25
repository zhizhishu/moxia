package op

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func setupFingerprintProfileTest(t *testing.T) context.Context {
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

// loadFingerprintProfilesByName reloads every row from the DB (not the cache) keyed
// by name, so a test asserts on what actually persisted.
func loadFingerprintProfilesByName(t *testing.T, ctx context.Context) map[string]model.FingerprintProfile {
	t.Helper()

	var profiles []model.FingerprintProfile
	if err := db.GetDB().WithContext(ctx).Order("id").Find(&profiles).Error; err != nil {
		t.Fatalf("reload profiles: %v", err)
	}
	byName := make(map[string]model.FingerprintProfile, len(profiles))
	for _, p := range profiles {
		byName[p.Name] = p
	}
	if len(byName) != len(profiles) {
		t.Fatalf("duplicate profile names in %+v", profiles)
	}
	return byName
}

// canonicalIdentity strips the two row-local fields (primary key + Seed) so a row can be
// compared field-for-field against the canonical preset it must converge to. Seed is excluded
// deliberately: convergence must NEVER rewrite it (that would change the device_id).
func canonicalIdentity(p model.FingerprintProfile) model.FingerprintProfile {
	p.ID, p.Seed = 0, ""
	return p
}

// assertConvergedTo pins that EVERY identity field of a row equals the canonical preset's —
// what stops a stale field (old UA, codex_exec originator, empty GenericUA) from surviving.
func assertConvergedTo(t *testing.T, got model.FingerprintProfile, want *model.FingerprintProfile) {
	t.Helper()

	if !reflect.DeepEqual(canonicalIdentity(got), canonicalIdentity(*want)) {
		t.Fatalf("profile %q did not converge to canonical\n got: %+v\nwant: %+v", want.Name, got, *want)
	}
}

// seedProfiles creates the given rows, failing the test on the first error.
func seedProfiles(t *testing.T, ctx context.Context, rows ...*model.FingerprintProfile) {
	t.Helper()

	for _, row := range rows {
		if err := db.GetDB().WithContext(ctx).Create(row).Error; err != nil {
			t.Fatalf("seed profile %q: %v", row.Name, err)
		}
	}
}

// refreshProfiles runs the boot convergence, failing the test on error.
func refreshProfiles(t *testing.T, ctx context.Context) {
	t.Helper()

	if err := fingerprintProfileRefreshCache(ctx); err != nil {
		t.Fatalf("refresh fingerprint cache: %v", err)
	}
}

// presetRow returns the row stored under a built-in's canonical name.
func presetRow(t *testing.T, ctx context.Context, name string) model.FingerprintProfile {
	t.Helper()

	byName := loadFingerprintProfilesByName(t, ctx)
	row, ok := byName[name]
	if !ok {
		t.Fatalf("built-in preset %q missing: %+v", name, byName)
	}
	return row
}

// An earlier build seeded a redundant all-empty "默认(Windows)" profile that duplicates the
// dropdown's ProfileID=0 option (so it showed THREE entries). The refresh must drop that exact
// auto-seed, converge the legacy "Linux 真机" preset onto its canonical "Linux · Debian"
// identity, and backfill the 2nd built-in.
func TestFingerprintProfileRefreshDropsRedundantDefault(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	seedProfiles(t, ctx,
		&model.FingerprintProfile{Name: "默认(Windows)", Seed: "stale-instance-seed"},
		&model.FingerprintProfile{Name: "Linux 真机", Seed: "linux-seed",
			ClaudeUserAgent: "claude-cli/2.1.186 (external, sdk-cli)", ClaudeOS: "Linux"})
	refreshProfiles(t, ctx)

	byName := loadFingerprintProfilesByName(t, ctx)
	for _, legacyName := range []string{"默认(Windows)", "Linux 真机", "Linux 真机 2 (Ubuntu)"} {
		if _, ok := byName[legacyName]; ok {
			t.Fatalf("%q must be dropped/converged away, got %+v", legacyName, byName)
		}
	}
	presets := builtinPresets()
	if len(byName) != len(presets) {
		t.Fatalf("expected exactly the %d built-in presets, got %d: %+v", len(presets), len(byName), byName)
	}
	for _, preset := range presets {
		assertConvergedTo(t, presetRow(t, ctx, preset.Name), preset)
	}
}

// Rows under a non-built-in name are never touched: the "默认(Windows)" cleanup only matches
// the ALL-EMPTY auto-seed, no built-in convergence applies, and the built-ins are never
// resurrected next to such a row (only an existing 1st built-in triggers a backfill).
func TestFingerprintProfileLeavesNonBuiltinRowsUntouched(t *testing.T) {
	t.Run("customised 默认(Windows) row", func(t *testing.T) {
		ctx := setupFingerprintProfileTest(t)
		seedProfiles(t, ctx, &model.FingerprintProfile{Name: "默认(Windows)", Seed: "x", ClaudeOS: "Windows"})
		refreshProfiles(t, ctx)

		var remaining []model.FingerprintProfile
		if err := db.GetDB().WithContext(ctx).Find(&remaining).Error; err != nil {
			t.Fatalf("reload profiles: %v", err)
		}
		if len(remaining) != 1 || remaining[0].Name != "默认(Windows)" || remaining[0].ClaudeOS != "Windows" {
			t.Fatalf("customised default-named profile must be preserved, got %+v", remaining)
		}
	})
	t.Run("custom macOS row beside the built-ins", func(t *testing.T) {
		ctx := setupFingerprintProfileTest(t)
		custom := &model.FingerprintProfile{
			Name: "我的 Mac 真机", Seed: "mac-custom-seed",
			ClaudeUserAgent: "claude-cli/2.1.212 (external, sdk-cli)", ClaudePackageVersion: "0.94.0",
			ClaudeRuntimeVersion: "v26.3.0", ClaudeOS: "MacOS", ClaudeArch: "x64", ClaudeTimeout: "600",
			CodexUserAgent:  "codex_cli_rs/0.145.0 (macOS 10.15.7; x86_64) unknown (codex_cli_rs; 0.145.0)",
			CodexOriginator: "codex_cli_rs", CodexBetaFeatures: "remote_compaction_v2",
			GenericUA: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) CustomAgent/1.0",
		}
		seedProfiles(t, ctx, append([]*model.FingerprintProfile{custom}, builtinPresets()...)...)
		refreshProfiles(t, ctx)

		byName := loadFingerprintProfilesByName(t, ctx)
		if len(byName) != 4 {
			t.Fatalf("three built-ins plus the custom row must survive, got %d: %+v", len(byName), byName)
		}
		if got := byName[custom.Name]; got.Seed != custom.Seed || got.ClaudeOS != "MacOS" ||
			got.ClaudeUserAgent != custom.ClaudeUserAgent || got.GenericUA != custom.GenericUA {
			t.Fatalf("custom macOS profile must be preserved byte-for-byte, got %+v", got)
		}
	})
}

// TestFingerprintProfileSeedsCanonicalBuiltins pins the FRESH-deploy path: an empty DB gets
// exactly the built-in presets from builtinPresets() (the single source of truth), with DISTINCT
// generic UAs, device seeds and per-distro codex UAs — and repeated refreshes stay idempotent.
func TestFingerprintProfileSeedsCanonicalBuiltins(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	refreshProfiles(t, ctx)
	refreshProfiles(t, ctx) // idempotent: no duplicate and no resurrection
	refreshProfiles(t, ctx)

	byName := loadFingerprintProfilesByName(t, ctx)
	presets := builtinPresets()
	if len(byName) != len(presets) {
		t.Fatalf("fresh deploy must seed exactly %d presets, got %d: %+v", len(presets), len(byName), byName)
	}
	for _, preset := range presets {
		got, ok := byName[preset.Name]
		if !ok {
			t.Fatalf("preset %q missing: %+v", preset.Name, byName)
		}
		assertConvergedTo(t, got, preset)
		if got.Seed != preset.Seed {
			t.Fatalf("preset %q seed = %q, want the derived %q", preset.Name, got.Seed, preset.Seed)
		}
	}
	debian, ubuntu := byName[builtinDebianPresetName], byName[builtinUbuntuPresetName]
	if debian.GenericUA != model.DefaultGenericUA || ubuntu.GenericUA != model.GenericUAUbuntu {
		t.Fatalf("generic UAs = %q / %q, want %q / %q", debian.GenericUA, ubuntu.GenericUA, model.DefaultGenericUA, model.GenericUAUbuntu)
	}
	if debian.GenericUA == ubuntu.GenericUA || debian.Seed == ubuntu.Seed || debian.CodexUserAgent == ubuntu.CodexUserAgent {
		t.Fatalf("the two Linux presets must carry DISTINCT generic UA / device seed / codex UA, got %+v", debian)
	}
}

// TestFingerprintProfileConvergesLegacyBuiltinInOneStep is the core of the redesign: a row left
// over from a MUCH older build — legacy "Linux 真机" name, claude 2.1.186, headless
// codex_exec/0.142.0, node v24.3.0, no GenericUA — lands on the CURRENT identity in a SINGLE
// refresh, rewriting the same row and keeping its own seed.
func TestFingerprintProfileConvergesLegacyBuiltinInOneStep(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	legacy := &model.FingerprintProfile{
		Name: "Linux 真机", Seed: "legacy-device-seed",
		ClaudeUserAgent: "claude-cli/2.1.186 (external, sdk-cli)", ClaudePackageVersion: "0.94.0",
		ClaudeRuntimeVersion: "v24.3.0", ClaudeOS: "Linux", ClaudeArch: "x64", ClaudeTimeout: "600",
		CodexUserAgent:  "codex_exec/0.142.0 (Debian 12.0.0; x86_64) unknown (codex_exec; 0.142.0)",
		CodexOriginator: "codex_exec", CodexBetaFeatures: "remote_compaction_v2",
		// GenericUA left empty: the field postdates this row.
	}
	seedProfiles(t, ctx, legacy)
	refreshProfiles(t, ctx)
	// Repeated refreshes must stay a no-op: the row's own seed is never rewritten and nothing
	// is resurrected (the seed assertion below therefore covers the idempotency case too).
	refreshProfiles(t, ctx)
	refreshProfiles(t, ctx)

	got := presetRow(t, ctx, builtinDebianPresetName)
	if got.ID != legacy.ID {
		t.Fatalf("convergence must rewrite the SAME row in place: id %d -> %d", legacy.ID, got.ID)
	}
	// Spelled out field by field so a regression names the exact stale value.
	if got.ClaudeUserAgent != model.DefaultClaudeHeaderUserAgent {
		t.Fatalf("claude UA = %q, want %q", got.ClaudeUserAgent, model.DefaultClaudeHeaderUserAgent)
	}
	if got.ClaudeRuntimeVersion != model.DefaultClaudeHeaderRuntimeVersion {
		t.Fatalf("claude runtime = %q, want %q", got.ClaudeRuntimeVersion, model.DefaultClaudeHeaderRuntimeVersion)
	}
	// The codex pair must be the current codex_cli_rs identity; the platform segment keeps the
	// preset's own distro token.
	wantCodexUA := model.DefaultCodexOriginator + "/" + model.DefaultCodexCLIVersion + " (Debian 12.0.0; x86_64) unknown (" + model.DefaultCodexOriginator + "; " + model.DefaultCodexCLIVersion + ")"
	if got.CodexUserAgent != wantCodexUA || got.CodexOriginator != model.DefaultCodexOriginator {
		t.Fatalf("codex identity = %q / %q, want %q / %q", got.CodexUserAgent, got.CodexOriginator, wantCodexUA, model.DefaultCodexOriginator)
	}
	if got.GenericUA != model.DefaultGenericUA {
		t.Fatalf("generic UA = %q, want DefaultGenericUA %q", got.GenericUA, model.DefaultGenericUA)
	}
	// ...and the whole struct, so no OTHER field is left on a stale value either.
	assertConvergedTo(t, got, builtinPresets()[0])
	// The row's own device seed is the one thing convergence must not touch.
	if got.Seed != "legacy-device-seed" {
		t.Fatalf("seed = %q, want the row's original seed preserved", got.Seed)
	}
	// The 2nd built-in is backfilled next to it; the retired macOS preset is not.
	byName := loadFingerprintProfilesByName(t, ctx)
	if _, ok := byName[builtinUbuntuPresetName]; !ok {
		t.Fatalf("2nd built-in must be backfilled, got %+v", byName)
	}
	if _, ok := byName[retiredMacOSPresetName]; ok {
		t.Fatalf("retired macOS preset must not be backfilled, got %+v", byName)
	}
}

// TestFingerprintProfileRenamesLegacyMacOSBuiltin pins the 2026-10-17 change: the legacy
// "macOS · Chrome" row is a first-class built-in again, so startup RENAMES it in place and
// converges every identity field. The row id survives, so a channel that had selected it keeps
// pointing at the SAME identity; a built-in's identity fields are system-managed (an operator
// edit is converged away), while the row's own seed is kept.
func TestFingerprintProfileRenamesLegacyMacOSBuiltin(t *testing.T) {
	legacyMac := func() *model.FingerprintProfile {
		return &model.FingerprintProfile{
			Name: "macOS · Chrome", Seed: "mac-seed",
			ClaudeUserAgent: "claude-cli/2.1.212 (external, sdk-cli)", ClaudePackageVersion: "0.94.0",
			ClaudeRuntimeVersion: "v26.3.0", ClaudeOS: "MacOS", ClaudeArch: "x64", ClaudeTimeout: "600",
			CodexUserAgent:  "codex_cli_rs/0.145.0 (macOS 10.15.7; x86_64) unknown (codex_cli_rs; 0.145.0)",
			CodexOriginator: "codex_cli_rs", CodexBetaFeatures: "remote_compaction_v2",
			GenericUA: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		}
	}
	t.Run("rename keeps the row id and the channel", func(t *testing.T) {
		ctx := setupFingerprintProfileTest(t)
		presets := builtinPresets()
		debian, ubuntu := *presets[0], *presets[1]
		debian.Seed, ubuntu.Seed = "keep-debian-seed", "keep-ubuntu-seed"
		macrow := legacyMac()
		seedProfiles(t, ctx, &debian, &ubuntu, macrow)
		channel := &model.Channel{Name: "channel-with-legacy-macos-profile", Cloak: model.ChannelCloak{Mode: "never", ProfileID: macrow.ID}}
		if err := db.GetDB().WithContext(ctx).Create(channel).Error; err != nil {
			t.Fatalf("seed channel pointing at legacy profile: %v", err)
		}
		refreshProfiles(t, ctx)

		byName := loadFingerprintProfilesByName(t, ctx)
		if len(byName) != 3 {
			t.Fatalf("expected all three built-ins kept, got %d: %+v", len(byName), byName)
		}
		if byName[builtinDebianPresetName].Seed != "keep-debian-seed" || byName[builtinUbuntuPresetName].Seed != "keep-ubuntu-seed" {
			t.Fatalf("existing preset seeds must be preserved, got %+v", byName)
		}
		if _, ok := byName[retiredMacOSPresetName]; ok {
			t.Fatalf("legacy macOS name must be renamed away, got %+v", byName)
		}
		mac, ok := byName[builtinMacOSPresetName]
		if !ok || mac.ID != macrow.ID {
			t.Fatalf("macOS built-in must keep row id %d under its canonical name, got %+v", macrow.ID, byName)
		}
		// The stale Chrome identity converged to the current CherryStudio one.
		assertConvergedTo(t, mac, presets[2])
		if mac.GenericUA != model.GenericUAMacOS || strings.Contains(mac.GenericUA, "Chrome/131") {
			t.Fatalf("legacy bare-Chrome macOS UA must be gone, got %q", mac.GenericUA)
		}
		if _, ok := FingerprintProfileGet(macrow.ID); !ok {
			t.Fatalf("old macOS profile id %d must still resolve after the rename", macrow.ID)
		}
		var persistedChannel model.Channel
		if err := db.GetDB().WithContext(ctx).First(&persistedChannel, channel.ID).Error; err != nil {
			t.Fatalf("reload channel pointing at legacy profile: %v", err)
		}
		if persistedChannel.Cloak.ProfileID != macrow.ID {
			t.Fatalf("refresh must not rewrite channel profile id: got %d want %d", persistedChannel.Cloak.ProfileID, macrow.ID)
		}
	})
	t.Run("an edited legacy row is renamed and converged", func(t *testing.T) {
		ctx := setupFingerprintProfileTest(t)
		edited := legacyMac()
		edited.Seed = "edited-mac-seed"
		edited.ClaudeUserAgent = "claude-cli/9.9.9 (external, sdk-cli)"
		edited.GenericUA = "Mozilla/5.0 (operator-pinned) CustomAgent/1.0"
		seedProfiles(t, ctx, edited)
		refreshProfiles(t, ctx)

		mac, ok := FingerprintProfileGet(edited.ID)
		if !ok {
			t.Fatalf("edited legacy row must survive the rename under the same id %d", edited.ID)
		}
		if mac.Name != builtinMacOSPresetName {
			t.Fatalf("legacy name must converge to %q, got %q", builtinMacOSPresetName, mac.Name)
		}
		if mac.ClaudeUserAgent == "claude-cli/9.9.9 (external, sdk-cli)" {
			t.Fatalf("operator edit to a built-in must be converged away, got %q", mac.ClaudeUserAgent)
		}
		// The row's OWN seed is the one thing a built-in convergence keeps.
		if mac.Seed != "edited-mac-seed" {
			t.Fatalf("row seed must be preserved, got %q", mac.Seed)
		}
	})
}

// When a deployment already has BOTH the canonical and the retired macOS preset
// rows (an operator created the old name before upgrading, or two builds raced),
// startup must not rename the legacy row into the occupied UNIQUE name. Both ids
// and their channel references stay intact; only the canonical row is converged.
func TestFingerprintProfileKeepsBothMacOSNamesWithoutUniqueConflict(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)
	presets := builtinPresets()
	debian, ubuntu := *presets[0], *presets[1]
	debian.Seed, ubuntu.Seed = "keep-debian", "keep-ubuntu"
	canonical := *presets[2]
	canonical.Seed = "keep-canonical"
	legacy := &model.FingerprintProfile{
		Name: retiredMacOSPresetName, Seed: "keep-legacy",
		ClaudeUserAgent: "claude-cli/2.1.212 (external, sdk-cli)",
		GenericUA:       "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
	}
	seedProfiles(t, ctx, &debian, &ubuntu, &canonical, legacy)
	canonicalChannel := &model.Channel{Name: "channel-canonical-macos", Cloak: model.ChannelCloak{Mode: "never", ProfileID: canonical.ID}}
	legacyChannel := &model.Channel{Name: "channel-legacy-macos", Cloak: model.ChannelCloak{Mode: "never", ProfileID: legacy.ID}}
	for _, ch := range []*model.Channel{canonicalChannel, legacyChannel} {
		if err := db.GetDB().WithContext(ctx).Create(ch).Error; err != nil {
			t.Fatalf("seed channel: %v", err)
		}
	}
	refreshProfiles(t, ctx)
	byName := loadFingerprintProfilesByName(t, ctx)
	gotCanonical, ok := byName[builtinMacOSPresetName]
	if !ok || gotCanonical.ID != canonical.ID {
		t.Fatalf("canonical macOS row must keep id %d, got %+v", canonical.ID, byName)
	}
	gotLegacy, ok := byName[retiredMacOSPresetName]
	if !ok || gotLegacy.ID != legacy.ID {
		t.Fatalf("legacy macOS row must keep id %d, got %+v", legacy.ID, byName)
	}
	assertConvergedTo(t, gotCanonical, presets[2])
	if gotCanonical.Seed != "keep-canonical" || gotLegacy.Seed != "keep-legacy" {
		t.Fatalf("seeds changed: canonical=%q legacy=%q", gotCanonical.Seed, gotLegacy.Seed)
	}
	if gotLegacy.ClaudeUserAgent != legacy.ClaudeUserAgent || gotLegacy.GenericUA != legacy.GenericUA {
		t.Fatalf("legacy row must stay untouched, got %+v", gotLegacy)
	}
	for _, ch := range []*model.Channel{canonicalChannel, legacyChannel} {
		var persisted model.Channel
		if err := db.GetDB().WithContext(ctx).First(&persisted, ch.ID).Error; err != nil {
			t.Fatalf("reload channel: %v", err)
		}
		if persisted.Cloak.ProfileID != ch.Cloak.ProfileID {
			t.Fatalf("channel %d profile reference changed: got %d want %d", ch.ID, persisted.Cloak.ProfileID, ch.Cloak.ProfileID)
		}
	}
	if _, ok := FingerprintProfileGet(legacy.ID); !ok {
		t.Fatalf("legacy profile id %d must remain resolvable", legacy.ID)
	}
	if _, ok := FingerprintProfileGet(canonical.ID); !ok {
		t.Fatalf("canonical profile id %d must remain resolvable", canonical.ID)
	}
}

// TestFingerprintProfileConvergeManagesBuiltinRows pins the DELIBERATE behaviour of the
// force-converge design: a built-in's identity fields are SYSTEM-MANAGED (an operator edit —
// here a pinned GenericUA + a frozen claude UA — is overwritten on the next restart), while its
// OWN seed is the one thing kept, an EMPTY seed is filled from the canonical derivation, and a
// built-in deleted by the operator is never resurrected. A row under ANY OTHER name stays
// untouched, because a custom identity belongs in a NEW profile.
func TestFingerprintProfileConvergeManagesBuiltinRows(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	const pinnedUA = "Mozilla/5.0 (operator-pinned) CustomAgent/1.0"
	mine := &model.FingerprintProfile{
		Name: "我的自定义", Seed: "seed-mine",
		ClaudeUserAgent: "claude-cli/1.0.0 (external, sdk-cli)", GenericUA: pinnedUA,
	}
	seedProfiles(t, ctx,
		&model.FingerprintProfile{Name: builtinDebianPresetName, Seed: "seed-debian",
			ClaudeUserAgent: "claude-cli/2.1.198 (external, sdk-cli)", ClaudeOS: "Linux", GenericUA: pinnedUA},
		&model.FingerprintProfile{Name: builtinUbuntuPresetName}, // Seed never persisted -> filled in
		mine)
	refreshProfiles(t, ctx)

	byName := loadFingerprintProfilesByName(t, ctx)
	assertConvergedTo(t, byName[builtinDebianPresetName], builtinPresets()[0])
	if got := byName[builtinDebianPresetName].Seed; got != "seed-debian" {
		t.Fatalf("built-in seed = %q, want the row's own seed kept", got)
	}
	if got, want := byName[builtinUbuntuPresetName].Seed, builtinPresets()[1].Seed; got != want || got == "" {
		t.Fatalf("empty seed must be filled with the derived %q, got %q", want, got)
	}
	got, ok := byName[mine.Name]
	if !ok || got.ClaudeUserAgent != mine.ClaudeUserAgent || got.GenericUA != pinnedUA || got.Seed != "seed-mine" {
		t.Fatalf("operator profile under a non-built-in name must be untouched, got %+v", got)
	}
}

// TestFingerprintProfileConvergeFillsEmptySeedOfFirstBuiltin keeps the ORIGINAL empty-seed
// scenario on the 1st built-in: a Debian row whose Seed was never persisted must get the
// canonical derived seed, or its device_id would be derived from an empty seed.
func TestFingerprintProfileConvergeFillsEmptySeedOfFirstBuiltin(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	seedProfiles(t, ctx, &model.FingerprintProfile{Name: builtinDebianPresetName})
	refreshProfiles(t, ctx)

	got := presetRow(t, ctx, builtinDebianPresetName)
	if want := builtinPresets()[0].Seed; got.Seed == "" || got.Seed != want {
		t.Fatalf("empty seed must be filled with the derived %q, got %q", want, got.Seed)
	}
}

// TestFingerprintProfileRefreshRespectsDeletedBuiltins: once an operator deletes the 1st
// built-in, none is resurrected on restart — force-converge only rewrites rows that are still
// there, it never re-creates a deliberately removed profile.
func TestFingerprintProfileRefreshRespectsDeletedBuiltins(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	seedProfiles(t, ctx, &model.FingerprintProfile{Name: "我的自定义", Seed: "seed-mine", ClaudeOS: "Linux"})
	refreshProfiles(t, ctx)

	byName := loadFingerprintProfilesByName(t, ctx)
	if len(byName) != 1 {
		t.Fatalf("deleted built-ins must not be resurrected, got %+v", byName)
	}
	if _, ok := byName["我的自定义"]; !ok {
		t.Fatalf("operator profile must survive, got %+v", byName)
	}
}

// TestFingerprintProfileSaveAlignsCodexOriginator 钉住保存时（create 与 update）的自动纠正：Originator
// 非空且不等于 UA 首 token 时改成那个 token，不拒绝保存；Originator 留空则保持留空（解析时再从
// UA 推导）；废弃的 codex-tui 家族存成 Rust CLI 那一对；非 codex UA 不改 Originator。已识别的
// 非空 Originator 必须等于 model.CodexOriginatorFromUserAgent 的推导值——relay 与指纹解析用同一份。
func TestFingerprintProfileSaveAlignsCodexOriginator(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)

	profile := &model.FingerprintProfile{Name: "align-on-save", CodexUserAgent: "codex_exec/1.2.3 (test)", CodexOriginator: "codex_cli_rs"}
	if err := FingerprintProfileCreate(profile, ctx); err != nil {
		t.Fatalf("create: %v", err)
	}
	if profile.CodexOriginator != "codex_exec" {
		t.Fatalf("create Originator = %q, want codex_exec (the UA's leading token)", profile.CodexOriginator)
	}
	if stored, ok := FingerprintProfileGet(profile.ID); !ok || stored.CodexOriginator != "codex_exec" {
		t.Fatalf("persisted Originator = %q (found %v), want codex_exec", stored.CodexOriginator, ok)
	}

	tui := &model.FingerprintProfile{
		Name:            "tui-on-save",
		CodexUserAgent:  "codex-tui/0.161.0 (Mac OS X 15.0; arm64) unknown (codex-tui; 0.161.0)",
		CodexOriginator: "codex-tui",
	}
	if err := FingerprintProfileCreate(tui, ctx); err != nil {
		t.Fatalf("create tui: %v", err)
	}
	if tui.CodexUserAgent != model.DefaultCodexHeaderUserAgent || tui.CodexOriginator != model.CodexOriginatorRustCLI {
		t.Fatalf("tui create stored as ua=%q originator=%q, want the Rust CLI pair", tui.CodexUserAgent, tui.CodexOriginator)
	}

	for _, tc := range []struct {
		name, ua, origin, wantUA, wantOrigin string
	}{
		{"mismatched cli UA corrected", "codex_cli_rs/9.9.9 (Ubuntu)", "codex_exec", "codex_cli_rs/9.9.9 (Ubuntu)", "codex_cli_rs"},
		{"matching pair kept", "codex_exec/0.1", "codex_exec", "codex_exec/0.1", "codex_exec"},
		{"empty originator stays empty", "codex_cli_rs/0.2", "", "codex_cli_rs/0.2", ""},
		{"deprecated tui rewritten", "codex-tui/0.2 (Mac)", "codex-tui", model.DefaultCodexHeaderUserAgent, model.CodexOriginatorRustCLI},
		{"mixed case tui rewritten", "Codex-TUI/1.0", "codex_exec", model.DefaultCodexHeaderUserAgent, model.CodexOriginatorRustCLI},
		{"non-codex UA untouched", "curl/8.0.0", "keep-me", "curl/8.0.0", "keep-me"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ua, origin := tc.ua, tc.origin
			got, err := FingerprintProfileUpdate(&model.FingerprintProfileUpdateRequest{
				ID: profile.ID, CodexUserAgent: &ua, CodexOriginator: &origin,
			}, ctx)
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if got.CodexUserAgent != tc.wantUA || got.CodexOriginator != tc.wantOrigin {
				t.Fatalf("stored ua=%q originator=%q, want %q / %q", got.CodexUserAgent, got.CodexOriginator, tc.wantUA, tc.wantOrigin)
			}
			// An EMPTY Originator is the deliberate "derive at send time" state, so the
			// cross-check applies only when BOTH sides name a recognised originator.
			derived := model.CodexOriginatorFromUserAgent(got.CodexUserAgent)
			if got.CodexOriginator != "" && derived != "" && got.CodexOriginator != derived {
				t.Fatalf("saved originator %q disagrees with the shared derivation %q", got.CodexOriginator, derived)
			}
		})
	}
}

// TestBuiltinPresetsTrackModelDefaults pins that every version-bearing preset field is composed
// from the model defaults instead of a hand-typed literal, so a CLI version bump moves all three
// presets (UA, package, runtime, codex pair, beta) on their next restart — no migration needed.
func TestBuiltinPresetsTrackModelDefaults(t *testing.T) {
	codexHead := model.DefaultCodexOriginator + "/" + model.DefaultCodexCLIVersion + " ("
	codexTail := " unknown (" + model.DefaultCodexOriginator + "; " + model.DefaultCodexCLIVersion + ")"
	for _, preset := range builtinPresets() {
		if preset.ClaudeUserAgent != model.DefaultClaudeHeaderUserAgent ||
			preset.ClaudePackageVersion != model.DefaultClaudeHeaderPackageVersion ||
			preset.ClaudeRuntimeVersion != model.DefaultClaudeHeaderRuntimeVersion {
			t.Fatalf("%q claude identity = %q / %q / %q, want %q / %q / %q", preset.Name,
				preset.ClaudeUserAgent, preset.ClaudePackageVersion, preset.ClaudeRuntimeVersion,
				model.DefaultClaudeHeaderUserAgent, model.DefaultClaudeHeaderPackageVersion, model.DefaultClaudeHeaderRuntimeVersion)
		}
		if !strings.HasPrefix(preset.CodexUserAgent, codexHead) || !strings.HasSuffix(preset.CodexUserAgent, codexTail) {
			t.Fatalf("%q codex UA = %q, want %q … %q", preset.Name, preset.CodexUserAgent, codexHead, codexTail)
		}
		if preset.CodexOriginator != model.DefaultCodexOriginator {
			t.Fatalf("%q originator = %q, want %q", preset.Name, preset.CodexOriginator, model.DefaultCodexOriginator)
		}
		if got := model.CodexOriginatorFromUserAgent(preset.CodexUserAgent); got != preset.CodexOriginator {
			t.Fatalf("%q originator %q disagrees with the UA-derived %q", preset.Name, preset.CodexOriginator, got)
		}
		if preset.CodexBetaFeatures != model.DefaultCodexHeaderBetaFeatures {
			t.Fatalf("%q beta = %q, want %q", preset.Name, preset.CodexBetaFeatures, model.DefaultCodexHeaderBetaFeatures)
		}
		if !strings.Contains(preset.GenericUA, "CherryStudio/2.2.12") {
			t.Fatalf("%q generic UA = %q, want CherryStudio/2.2.12", preset.Name, preset.GenericUA)
		}
	}
}

// TestFingerprintProfileConvergesStaleBuiltinGenericUA pins that a persisted built-in
// profile carrying an older CherryStudio UA is rewritten to the current model default
// on boot, while an operator-defined custom profile keeps its pinned UA untouched.
func TestFingerprintProfileConvergesStaleBuiltinGenericUA(t *testing.T) {
	ctx := setupFingerprintProfileTest(t)
	stale := *builtinPresets()[0]
	stale.Seed = "stale-debian-seed"
	stale.GenericUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) CherryStudio/1.5.11 Chrome/138.0.7204.243 Electron/37.4.0 Safari/537.36"
	custom := &model.FingerprintProfile{
		Name:      "operator-custom",
		Seed:      "custom-seed",
		GenericUA: "Mozilla/5.0 (X11; Linux x86_64) CustomAgent/1.0",
	}
	seedProfiles(t, ctx, &stale, custom)
	refreshProfiles(t, ctx)

	got := presetRow(t, ctx, builtinDebianPresetName)
	if got.GenericUA != model.DefaultGenericUA || !strings.Contains(got.GenericUA, "CherryStudio/2.2.12") {
		t.Fatalf("stale built-in generic UA = %q, want %q", got.GenericUA, model.DefaultGenericUA)
	}
	if got.Seed != "stale-debian-seed" {
		t.Fatalf("built-in row seed = %q, want the row's own seed preserved", got.Seed)
	}
	byName := loadFingerprintProfilesByName(t, ctx)
	customGot, ok := byName[custom.Name]
	if !ok || customGot.GenericUA != custom.GenericUA {
		t.Fatalf("custom profile must keep its UA %q, got %+v", custom.GenericUA, customGot)
	}
}
