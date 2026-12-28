package op

import (
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func assertChannelProtocolDraft(t *testing.T, ch *model.Channel, wantType outbound.OutboundType) {
	t.Helper()
	if ch.Type != wantType {
		t.Fatalf("type = %d, want %d", ch.Type, wantType)
	}
	if !slices.Equal(ch.SelectedModels, []string{"wire-base"}) {
		t.Fatalf("selected_models = %#v, want [wire-base]", ch.SelectedModels)
	}
	if ch.Model != "wire-base" || ch.CustomModel != "" {
		t.Fatalf("legacy model fields = %q/%q, want wire-base/empty", ch.Model, ch.CustomModel)
	}
	if !slices.Equal(ch.DiscoveredModels, []string{"candidate-a"}) {
		t.Fatalf("discovered_models = %#v, want [candidate-a]", ch.DiscoveredModels)
	}
	if len(ch.ModelMapping) != 1 || ch.ModelMapping["alias-a"] != "wire-base" {
		t.Fatalf("model_mapping = %#v, want alias-a -> wire-base", ch.ModelMapping)
	}
	if !slices.Equal(ch.ModelMappingAliasOnly, []string{"alias-a"}) {
		t.Fatalf("model_mapping_alias_only = %#v, want [alias-a]", ch.ModelMappingAliasOnly)
	}
	if got, ok := model.ModelMappingLookup(ch.ModelMapping, "alias-a"); !ok || got != "wire-base" {
		t.Fatalf("alias lookup = %q/%t, want wire-base/true", got, ok)
	}
	hidden := model.ChannelHiddenOriginalModelSet(ch)
	if len(hidden) != 1 {
		t.Fatalf("hidden original set = %#v, want only wire-base", hidden)
	}
	if _, ok := hidden["wire-base"]; !ok {
		t.Fatalf("hidden original set = %#v, want wire-base", hidden)
	}
	served := channelServedModels(*ch)
	if len(served) != 1 {
		t.Fatalf("served models = %#v, want only the alias", served)
	}
	if sm, ok := served["alias-a"]; !ok || sm.upstream != "wire-base" {
		t.Fatalf("served alias = %#v/%t, want wire-base/true", sm, ok)
	}
	if _, ok := served["wire-base"]; ok {
		t.Fatalf("direct wire-base must stay hidden while alias-only is enabled: %#v", served)
	}
	if wire, ok := channelWireModel(*ch, "wire-base"); ok || wire != "" {
		t.Fatalf("direct wire-base wire model = %q/%t, want hidden", wire, ok)
	}
	if wire, ok := channelWireModel(*ch, "alias-a"); !ok || wire != "wire-base" {
		t.Fatalf("alias wire model = %q/%t, want wire-base/true", wire, ok)
	}
	if ch.KeySelectStrategy != model.KeySelectStrategySticky || !ch.ThinkingToContent {
		t.Fatalf("unrelated settings changed: strategy=%d thinking=%t", ch.KeySelectStrategy, ch.ThinkingToContent)
	}
	if len(ch.Keys) != 1 || ch.Keys[0].ChannelKey != "fixture-key" {
		t.Fatalf("keys changed across protocol saves: %#v", ch.Keys)
	}
}

func TestChannelProtocolRoundTripPreservesSelectionMappingAndAliasOnly(t *testing.T) {
	ctx := setupChannelImportTest(t)
	baseURLs := []model.BaseUrl{{URL: "https://upstream.example"}}
	ch := model.Channel{
		Name:                  "protocol-roundtrip",
		Type:                  outbound.OutboundTypeOpenAIResponse,
		Enabled:               true,
		BaseUrls:              baseURLs,
		Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-key"}},
		SelectedModels:        []string{"wire-base"},
		Model:                 "wire-base",
		DiscoveredModels:      []string{"candidate-a"},
		ModelMapping:          map[string]string{"alias-a": "wire-base"},
		ModelMappingAliasOnly: []string{"alias-a"},
		KeySelectStrategy:     model.KeySelectStrategySticky,
		ThinkingToContent:     true,
		CircuitMode:           model.CircuitModeGentle,
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	assertChannelProtocolDraft(t, &ch, outbound.OutboundTypeOpenAIResponse)

	readBack := func(want outbound.OutboundType) *model.Channel {
		t.Helper()
		var stored model.Channel
		if err := db.GetDB().WithContext(ctx).Preload("Keys").First(&stored, ch.ID).Error; err != nil {
			t.Fatalf("read channel %d from database: %v", ch.ID, err)
		}
		assertChannelProtocolDraft(t, &stored, want)
		if err := channelRefreshCache(ctx); err != nil {
			t.Fatalf("refresh channel cache: %v", err)
		}
		cached, err := ChannelGet(ch.ID, ctx)
		if err != nil {
			t.Fatalf("read channel %d from cache: %v", ch.ID, err)
		}
		assertChannelProtocolDraft(t, cached, want)
		return cached
	}

	current := readBack(outbound.OutboundTypeOpenAIResponse)
	// Cover all existing protocol types, including the dedicated ones that keep
	// the model catalog and only warn in the editor before saving.
	for _, typ := range []outbound.OutboundType{
		outbound.OutboundTypeOpenAIChat,
		outbound.OutboundTypeAnthropic,
		outbound.OutboundTypeGemini,
		outbound.OutboundTypeOpenAIEmbedding,
		outbound.OutboundTypeCustomOpenAIChat,
		outbound.OutboundTypeSystemOne,
		outbound.OutboundTypeOpenAIDecisions,
		outbound.OutboundTypeOpenAIModeration,
		outbound.OutboundTypeOpenAIResponse,
	} {
		typ := typ
		rev := current.ConfigRevision
		base := append([]model.BaseUrl(nil), baseURLs...)
		updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
			ID:               ch.ID,
			ExpectedRevision: &rev,
			Type:             &typ,
			BaseUrls:         &base,
		}, ctx)
		if err != nil {
			t.Fatalf("switch type to %d: %v", typ, err)
		}
		if updated.ConfigRevision != rev+1 {
			t.Fatalf("switch type to %d: revision = %d, want %d", typ, updated.ConfigRevision, rev+1)
		}
		assertChannelProtocolDraft(t, updated, typ)
		current = readBack(typ)
	}
}

func TestChannelProtocolSwitchPreservesLegacyCSVModels(t *testing.T) {
	ctx := setupChannelImportTest(t)
	legacy := model.Channel{
		Name:                  "legacy-csv-protocol",
		Type:                  outbound.OutboundTypeOpenAIResponse,
		Enabled:               true,
		BaseUrls:              []model.BaseUrl{{URL: "https://upstream.example"}},
		Model:                 "legacy-a",
		CustomModel:           "legacy-b",
		ModelMapping:          map[string]string{"legacy-alias": "legacy-a"},
		ModelMappingAliasOnly: []string{"legacy-alias"},
	}
	if err := db.GetDB().WithContext(ctx).Create(&legacy).Error; err != nil {
		t.Fatalf("seed legacy channel: %v", err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatalf("refresh channel cache: %v", err)
	}
	got, err := ChannelGet(legacy.ID, ctx)
	if err != nil {
		t.Fatalf("read legacy channel: %v", err)
	}
	assertLegacy := func(label string, ch *model.Channel) {
		t.Helper()
		if !slices.Equal(ch.SelectedModels, []string{"legacy-a", "legacy-b"}) || ch.Model != "legacy-a,legacy-b" || ch.CustomModel != "" {
			t.Fatalf("%s: legacy models = %#v model=%q custom=%q", label, ch.SelectedModels, ch.Model, ch.CustomModel)
		}
		if len(ch.ModelMapping) != 1 || ch.ModelMapping["legacy-alias"] != "legacy-a" {
			t.Fatalf("%s: model_mapping = %#v", label, ch.ModelMapping)
		}
		if !slices.Equal(ch.ModelMappingAliasOnly, []string{"legacy-alias"}) {
			t.Fatalf("%s: model_mapping_alias_only = %#v", label, ch.ModelMappingAliasOnly)
		}
	}
	assertLegacy("cache readback", got)

	rev := got.ConfigRevision
	typ := outbound.OutboundTypeOpenAIDecisions
	base := []model.BaseUrl{{URL: "https://upstream.example"}}
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID:               legacy.ID,
		ExpectedRevision: &rev,
		Type:             &typ,
		BaseUrls:         &base,
	}, ctx)
	if err != nil {
		t.Fatalf("switch legacy channel type: %v", err)
	}
	assertLegacy("protocol switch response", updated)
	if hidden := model.ChannelHiddenOriginalModelSet(updated); len(hidden) != 1 {
		t.Fatalf("hidden original set = %#v, want legacy-a only", hidden)
	} else if _, ok := hidden["legacy-a"]; !ok {
		t.Fatalf("hidden original set = %#v, want legacy-a", hidden)
	}
}

func TestChannelExplicitEmptyClearsSelectionMappingAndCapabilities(t *testing.T) {
	ctx := setupChannelImportTest(t)
	baseURLs := []model.BaseUrl{{URL: "https://upstream.example"}}
	ch := model.Channel{
		Name:                  "explicit-empty",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		BaseUrls:              baseURLs,
		Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-key"}},
		SelectedModels:        []string{"wire-base"},
		Model:                 "wire-base",
		DiscoveredModels:      []string{"candidate-a"},
		ModelMapping:          map[string]string{"alias-a": "wire-base"},
		ModelMappingAliasOnly: []string{"alias-a"},
		Capabilities:          []string{model.CapabilityEmbeddings},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rev := ch.ConfigRevision
	emptyModels := []string{}
	emptyMapping := map[string]string{}
	emptyAliasOnly := []string{}
	emptyDiscovered := []string{}
	emptyCapabilities := []string{}
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID:                    ch.ID,
		ExpectedRevision:      &rev,
		SelectedModels:        &emptyModels,
		ModelMapping:          &emptyMapping,
		ModelMappingAliasOnly: &emptyAliasOnly,
		DiscoveredModels:      &emptyDiscovered,
		Capabilities:          &emptyCapabilities,
	}, ctx)
	if err != nil {
		t.Fatalf("clear fields explicitly: %v", err)
	}
	assertChannelExplicitEmpty := func(label string, got *model.Channel) {
		t.Helper()
		if got.SelectedModels == nil || len(got.SelectedModels) != 0 {
			t.Fatalf("%s: selected_models = %#v, want non-nil empty", label, got.SelectedModels)
		}
		if got.Model != "" || got.CustomModel != "" {
			t.Fatalf("%s: legacy model fields = %q/%q, want empty", label, got.Model, got.CustomModel)
		}
		if got.DiscoveredModels == nil || len(got.DiscoveredModels) != 0 {
			t.Fatalf("%s: discovered_models = %#v, want non-nil empty", label, got.DiscoveredModels)
		}
		if got.ModelMapping == nil || len(got.ModelMapping) != 0 {
			t.Fatalf("%s: model_mapping = %#v, want non-nil empty", label, got.ModelMapping)
		}
		if got.ModelMappingAliasOnly == nil || len(got.ModelMappingAliasOnly) != 0 {
			t.Fatalf("%s: model_mapping_alias_only = %#v, want non-nil empty", label, got.ModelMappingAliasOnly)
		}
		if got.Capabilities == nil || len(got.Capabilities) != 0 {
			t.Fatalf("%s: capabilities = %#v, want non-nil empty", label, got.Capabilities)
		}
		if hidden := model.ChannelHiddenOriginalModelSet(got); len(hidden) != 0 {
			t.Fatalf("%s: hidden original set = %#v, want empty", label, hidden)
		}
		if served := channelServedModels(*got); len(served) != 0 {
			t.Fatalf("%s: served models = %#v, want empty", label, served)
		}
	}
	assertChannelExplicitEmpty("update response", updated)

	var stored model.Channel
	if err := db.GetDB().WithContext(ctx).First(&stored, ch.ID).Error; err != nil {
		t.Fatalf("read cleared channel from database: %v", err)
	}
	assertChannelExplicitEmpty("database", &stored)
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatalf("refresh channel cache: %v", err)
	}
	cached, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("read cleared channel from cache: %v", err)
	}
	assertChannelExplicitEmpty("cache", cached)

	// Create also treats explicit empty slices/maps as empty, not as a fallback
	// to legacy CSV or defaults.
	emptyCreate := model.Channel{
		Name:                  "explicit-empty-create",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		BaseUrls:              baseURLs,
		Keys:                  []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-key"}},
		SelectedModels:        []string{},
		Model:                 "",
		DiscoveredModels:      []string{},
		ModelMapping:          map[string]string{},
		ModelMappingAliasOnly: []string{},
		Capabilities:          []string{},
	}
	if err := ChannelCreate(&emptyCreate, ctx); err != nil {
		t.Fatalf("create explicit-empty channel: %v", err)
	}
	var created model.Channel
	if err := db.GetDB().WithContext(ctx).First(&created, emptyCreate.ID).Error; err != nil {
		t.Fatalf("read explicit-empty channel from database: %v", err)
	}
	assertChannelExplicitEmpty("create database", &created)
	createdCache, err := ChannelGet(emptyCreate.ID, ctx)
	if err != nil {
		t.Fatalf("read explicit-empty channel from cache: %v", err)
	}
	assertChannelExplicitEmpty("create cache", createdCache)
}
