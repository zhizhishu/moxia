package fingerprint

import (
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/snapshot"
)

// This package deliberately does not import op: both an empty store and direct
// snapshot publication must work without InitCache or a registered seed provider.
func TestSnapshotFallbackWithoutOp(t *testing.T) {
	settings := snapshot.Settings.GetAll()
	profiles := snapshot.FingerprintProfiles.GetAll()
	snapshot.Settings.Clear()
	snapshot.FingerprintProfiles.Clear()
	t.Cleanup(func() {
		snapshot.Settings.ReplaceAll(settings)
		snapshot.FingerprintProfiles.ReplaceAll(profiles)
	})
	channel := &model.Channel{Cloak: model.ChannelCloak{ProfileID: 99}}
	if Resolve(channel).HasProfile() {
		t.Fatal("dangling profile should fall back")
	}
	var fallback Resolved
	if fallback.ClaudeUserAgent() != model.DefaultClaudeHeaderUserAgent || !fallback.ClaudeStabilize() {
		t.Fatal("zero-store defaults changed")
	}
	if fallback.CodexUserAgent() != model.DefaultCodexHeaderUserAgent || fallback.CodexOriginator() != model.DefaultCodexOriginator {
		t.Fatal("default Codex pair changed")
	}
	if id := fallback.ClaudeDeviceID(); len(id) != 64 || fallback.ClaudeDeviceID() != id {
		t.Fatal("fallback device is not process-stable")
	}
	if id := fallback.CodexInstallationID(); len(id) != 36 || fallback.CodexInstallationID() != id {
		t.Fatal("fallback installation is not process-stable")
	}
	snapshot.Settings.Set(model.SettingKeyClaudeHeaderUserAgent, " custom-ua ")
	snapshot.Settings.Set(model.SettingKeyClaudeHeaderStabilize, "invalid")
	if fallback.ClaudeUserAgent() != "custom-ua" || !fallback.ClaudeStabilize() {
		t.Fatal("setting/invalid-bool fallback changed")
	}
	flag := false
	snapshot.FingerprintProfiles.Set(99, model.FingerprintProfile{ID: 99, Seed: "profile", ClaudeStabilize: &flag, CodexUserAgent: "codex_exec/1.0", CodexOriginator: "codex_cli_rs"})
	resolved := Resolve(channel)
	if !resolved.HasProfile() || resolved.ClaudeStabilize() || resolved.CodexOriginator() != "codex_exec" {
		t.Fatal("published profile or pairing correction lost")
	}
	snapshot.FingerprintProfiles.Del(99)
	if Resolve(channel).HasProfile() {
		t.Fatal("deleted profile did not fall back")
	}
	if !resolved.HasProfile() || resolved.ClaudeStabilize() {
		t.Fatal("deletion mutated already-resolved profile")
	}
}
