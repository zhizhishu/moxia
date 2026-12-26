package snapshot_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/fingerprint"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestNoInitCacheFallbackAndIdentityProvider(t *testing.T) {
	previousSettings := snapshot.Settings.GetAll()
	previousProfiles := snapshot.FingerprintProfiles.GetAll()
	snapshot.Settings.Clear()
	snapshot.FingerprintProfiles.Clear()
	t.Cleanup(func() {
		snapshot.Settings.ReplaceAll(previousSettings)
		snapshot.FingerprintProfiles.ReplaceAll(previousProfiles)
	})
	if _, err := snapshot.SettingGetString(model.SettingKeyProxyURL); err == nil {
		t.Fatal("missing setting must error")
	}
	if fingerprint.Resolve(nil).HasProfile() {
		t.Fatal("nil channel selected a profile")
	}
	if fingerprint.Resolve(&model.Channel{Cloak: model.ChannelCloak{ProfileID: -1}}).HasProfile() {
		t.Fatal("invalid profile selected")
	}
	if got := (fingerprint.Resolved{}).ClaudeUserAgent(); got != model.DefaultClaudeHeaderUserAgent {
		t.Fatalf("fallback UA %q", got)
	}
	// No InitCache: both directions must share op's once-cached random seed.
	if got, want := snapshot.ClaudeFingerprintDeviceID(), op.ClaudeFingerprintDeviceID(); got != want {
		t.Fatalf("device %q != %q", got, want)
	}
	if got, want := snapshot.CodexInstallationID(), op.CodexInstallationID(); got != want {
		t.Fatalf("installation %q != %q", got, want)
	}
	for _, seed := range []string{"", " test-seed "} {
		if snapshot.ClaudeFingerprintDeviceIDForSeed(seed) != op.ClaudeFingerprintDeviceIDForSeed(seed) ||
			snapshot.CodexInstallationIDForSeed(seed) != op.CodexInstallationIDForSeed(seed) {
			t.Fatalf("seed derivation differs: %q", seed)
		}
	}
}

func TestPublishedOpWritesAndSynchronousAuditRecorder(t *testing.T) {
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "snapshot.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(model.SettingKeyUpstreamHTTP1HeaderOrder, "false"); err != nil {
		t.Fatal(err)
	}
	if v, err := snapshot.SettingGetBool(model.SettingKeyUpstreamHTTP1HeaderOrder); err != nil || v {
		t.Fatalf("setting write: %v %v", v, err)
	}
	if err := op.SettingSetInt(model.SettingKeyFirstTokenTimeOutDefault, 37); err != nil {
		t.Fatal(err)
	}
	if v, err := snapshot.SettingGetString(model.SettingKeyFirstTokenTimeOutDefault); err != nil || v != "37" {
		t.Fatalf("int write: %q %v", v, err)
	}
	profile := &model.FingerprintProfile{Name: "snapshot test", Seed: "test", CodexUserAgent: "codex_exec/1.0", CodexOriginator: "codex_exec"}
	if err := op.FingerprintProfileCreate(profile, ctx); err != nil {
		t.Fatal(err)
	}
	channel := &model.Channel{Name: "snapshot test", Enabled: true, Type: model.ChannelTypeOpenAIChat,
		Model: "test-model", BaseUrls: []model.BaseUrl{{URL: "https://test.invalid"}}, Cloak: model.ChannelCloak{ProfileID: profile.ID}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "test-key"}}}
	if err := op.ChannelCreate(channel, ctx); err != nil {
		t.Fatal(err)
	}
	if r := fingerprint.Resolve(channel); !r.HasProfile() || r.CodexOriginator() != "codex_exec" {
		t.Fatal("profile create not published")
	}
	name := "snapshot updated"
	if _, err := op.FingerprintProfileUpdate(&model.FingerprintProfileUpdateRequest{ID: profile.ID, Name: &name}, ctx); err != nil {
		t.Fatal(err)
	}
	if r := fingerprint.Resolve(channel); r.ProfileName() != name {
		t.Fatal("profile update not published")
	}
	if _, err := op.ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, Name: &name}, ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := snapshot.ChannelGet(channel.ID); err != nil || v.Name != name {
		t.Fatalf("channel update: %v %v", v, err)
	}
	if err := op.ChannelBaseUrlUpdate(channel.ID, []model.BaseUrl{{URL: "https://test.invalid"}}); err != nil {
		t.Fatal(err)
	}
	key := channel.Keys[0]
	if err := op.ChannelKeyRecordUse(key, 200, 123, 1); err != nil {
		t.Fatal(err)
	}
	if v, _ := snapshot.ChannelGet(channel.ID); v.Keys[0].LastUseTimeStamp != 123 || v.BaseUrls[0].URL != "https://test.invalid" {
		t.Fatal("runtime channel write not published")
	}
	if err := op.ChannelEnabled(channel.ID, false, ctx); err != nil {
		t.Fatal(err)
	}
	if v, _ := snapshot.ChannelGet(channel.ID); v.Enabled {
		t.Fatal("disable not published")
	}
	if err := op.FingerprintProfileDelete(profile.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if fingerprint.Resolve(channel).HasProfile() {
		t.Fatal("deleted profile did not fall back")
	}
	if err := op.ChannelDel(channel.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.ChannelGet(channel.ID); err == nil {
		t.Fatal("deleted channel remains")
	}
	recorder := snapshot.CurrentAuditRecorder()
	if recorder == nil {
		t.Fatal("op did not register recorder")
	}
	insert := recorder.Begin()
	if insert == nil {
		t.Fatal("recorder missing store")
	}
	rec := &model.RequestAuditRecord{APIKeyID: 17, ChannelID: 23, Method: "local", Verdict: "block", SampleText: "sample", CostState: "platform_zero"}
	if err := insert(rec); err != nil {
		t.Fatal(err)
	}
	var stored model.RequestAuditRecord
	if err := db.GetDB().First(&stored, rec.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.APIKeyID != 17 || stored.ChannelID != 23 || stored.Method != "local" || stored.Verdict != "block" || stored.SampleText != "sample" || stored.CostState != "platform_zero" {
		t.Fatalf("insert changed fields: %+v", stored)
	}
}

func TestModelAuditSaveValidationMatchesRuntimeParser(t *testing.T) {
	cases := []string{"", "null", "{}", "[]", "{", `{"enabled":true}`, `{"scope":"bad"}`,
		`{"enabled":true,"channel_id":1,"model":"m"}`, `{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":0.5}}}`,
		`{"openai":{"channel_id":0}}`, `{"openai":{"channel_id":1,"model":" "}}`,
		`{"openai":{"channel_id":1,"model":"m","category_thresholds":{"unknown":0.5}}}`,
		`{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":0}}}`,
		`{"rules":[{"id":"a","instructions":"q"}]}`, `{"rules":[{"id":"a","literals":[" "]}]}`,
		`{"rules":[{"id":"a","literals":["x"]}]}`, `{"rules":[{"id":"a","instructions":"q","threshold":0}]}`,
		`{"rules":[{"id":"a","instructions":"q","action":"bad"}]}`, `{"rules":[{"id":" "}]}`,
		`{"rules":[{"id":"a","instructions":"q"},{"id":"a","instructions":"q"}]}`,
		`{"text_retention_days":"bad"}`, `{"rules":[null]}`, `{"rules":[{"id":7}]}`,
		`{"openai":{"channel_id":"bad"}}`}
	for _, raw := range cases {
		cfg, wantErr := requestaudit.ParseConfig(raw)
		if wantErr == nil && cfg != nil && cfg.Enabled && cfg.Incomplete() {
			wantErr = requestaudit.ErrInvalidConfig
		}
		gotErr := model.ValidateRequestAuditConfig(raw)
		if (gotErr == nil) != (wantErr == nil) {
			t.Errorf("%s: save %v parser %v", raw, gotErr, wantErr)
			continue
		}
		if gotErr != nil && gotErr.Error() != wantErr.Error() {
			t.Errorf("%s: save %q parser %q", raw, gotErr, wantErr)
		}
		if gotErr != nil && !errors.Is(gotErr, model.ErrInvalidRequestAuditConfig) {
			t.Errorf("missing model error sentinel: %v", gotErr)
		}
	}
	if err := model.ValidateRequestAuditConfig(strings.Repeat(" ", 3)); err != nil {
		t.Fatal(err)
	}
}

func TestChannelModelNormalizationMatchesRequestRule(t *testing.T) {
	for _, name := range []string{"", "[1m]", "[1m][1m]", " [1m] [1m] ", "OpUs[1M]", "claude-opus-4.7[1m]", "fable[1m]", "sonnet[1m]", "claude-haiku-4-5[1m]", "gpt[1m]", "opus", "x[1m]-pre"} {
		trimmed := strings.TrimSpace(name)
		want := trimmed
		if base, suffix := transformermodel.StripOneMillionSuffix(trimmed); suffix {
			want = base
			if normalized := transformermodel.NormalizeAnthropicModelAlias(trimmed); normalized != trimmed {
				want = normalized
			}
		}
		if got := model.CleanOneMillionCapabilityModelName(name); got != want {
			t.Errorf("%q: clean %q want %q", name, got, want)
		}
		if got, want := model.ModelNameWantsAnthropicContext1M(name), transformermodel.AnthropicModelWantsOneMillionBeta(name); got != want {
			t.Errorf("%q: 1M %v want %v", name, got, want)
		}
	}
}

func TestChannelTypeAliasAndRetiredSlot(t *testing.T) {
	pairs := []struct {
		model    model.ChannelType
		outbound outbound.OutboundType
		number   int
	}{
		{model.ChannelTypeOpenAIChat, outbound.OutboundTypeOpenAIChat, 0},
		{model.ChannelTypeOpenAIResponse, outbound.OutboundTypeOpenAIResponse, 1},
		{model.ChannelTypeAnthropic, outbound.OutboundTypeAnthropic, 2},
		{model.ChannelTypeGemini, outbound.OutboundTypeGemini, 3},
		{model.ChannelTypeOpenAIEmbedding, outbound.OutboundTypeOpenAIEmbedding, 5},
		{model.ChannelTypeCustomOpenAIChat, outbound.OutboundTypeCustomOpenAIChat, 6},
		{model.ChannelTypeSystemOne, outbound.OutboundTypeSystemOne, 7},
		{model.ChannelTypeOpenAIDecisions, outbound.OutboundTypeOpenAIDecisions, 8},
		{model.ChannelTypeOpenAIModeration, outbound.OutboundTypeOpenAIModeration, 9},
	}
	for _, pair := range pairs {
		var protocol outbound.OutboundType = pair.model
		var stored model.ChannelType = pair.outbound
		if int(protocol) != pair.number || int(stored) != pair.number {
			t.Fatalf("renumbered: %+v", pair)
		}
	}
	if outbound.Get(outbound.OutboundType(4)) != nil || outbound.IsChatChannelType(4) || outbound.IsEmbeddingChannelType(4) {
		t.Fatal("retired slot reused")
	}
}
