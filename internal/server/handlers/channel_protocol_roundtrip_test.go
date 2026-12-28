package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestChannelHTTPProtocolRoundTripPreservesDraftAndExplicitEmpty(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "channel_protocol_roundtrip.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(closeChannelTestDB)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()

	decodeChannel := func(rec *httptest.ResponseRecorder) model.Channel {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var envelope struct {
			Code int
			Data json.RawMessage
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode envelope: %v body=%s", err, rec.Body.String())
		}
		if envelope.Code != http.StatusOK {
			t.Fatalf("envelope code = %d body=%s", envelope.Code, rec.Body.String())
		}
		var ch model.Channel
		if err := json.Unmarshal(envelope.Data, &ch); err != nil {
			t.Fatalf("decode channel: %v data=%s", err, string(envelope.Data))
		}
		return ch
	}
	assertDraft := func(label string, ch model.Channel, wantType int) {
		t.Helper()
		if int(ch.Type) != wantType {
			t.Fatalf("%s: type = %d, want %d", label, ch.Type, wantType)
		}
		if !slices.Equal(ch.SelectedModels, []string{"wire-base"}) {
			t.Fatalf("%s: selected_models = %#v, want [wire-base]", label, ch.SelectedModels)
		}
		if ch.Model != "wire-base" || ch.CustomModel != "" {
			t.Fatalf("%s: legacy model fields = %q/%q, want wire-base/empty", label, ch.Model, ch.CustomModel)
		}
		if !slices.Equal(ch.DiscoveredModels, []string{"candidate-a"}) {
			t.Fatalf("%s: discovered_models = %#v, want [candidate-a]", label, ch.DiscoveredModels)
		}
		if len(ch.ModelMapping) != 1 || ch.ModelMapping["alias-a"] != "wire-base" {
			t.Fatalf("%s: model_mapping = %#v, want alias-a -> wire-base", label, ch.ModelMapping)
		}
		if !slices.Equal(ch.ModelMappingAliasOnly, []string{"alias-a"}) {
			t.Fatalf("%s: model_mapping_alias_only = %#v, want [alias-a]", label, ch.ModelMappingAliasOnly)
		}
		if ch.KeySelectStrategy != model.KeySelectStrategySticky || !ch.ThinkingToContent {
			t.Fatalf("%s: unrelated settings changed: strategy=%d thinking=%t", label, ch.KeySelectStrategy, ch.ThinkingToContent)
		}
	}
	baseURLs := []map[string]any{{"url": "http://127.0.0.1:9", "delay": 0}}
	createBody := map[string]any{
		"name":                     "http-protocol-roundtrip",
		"type":                     1,
		"enabled":                  true,
		"base_urls":                baseURLs,
		"keys":                     []map[string]any{{"enabled": true, "channel_key": "fixture-http"}},
		"model":                    "wire-base",
		"selected_models":          []string{"wire-base"},
		"discovered_models":        []string{"candidate-a"},
		"model_mapping":            map[string]string{"alias-a": "wire-base"},
		"model_mapping_alias_only": []string{"alias-a"},
		"key_select_strategy":      1,
		"thinking_to_content":      true,
	}
	created := decodeChannel(channelPlanHandlerPost(t, "/api/v1/channel/create", createChannel, createBody))
	if created.ID <= 0 || created.ConfigRevision != 1 {
		t.Fatalf("created channel = %+v", created)
	}
	assertDraft("create response", created, 1)
	stored, err := op.ChannelGet(created.ID, ctx)
	if err != nil {
		t.Fatalf("read created channel: %v", err)
	}
	assertDraft("create readback", *stored, 1)

	rev := created.ConfigRevision
	switchType := func(wantType int, label string) model.Channel {
		t.Helper()
		body := map[string]any{
			"id":                created.ID,
			"expected_revision": rev,
			"type":              wantType,
			"base_urls":         baseURLs,
		}
		updated := decodeChannel(channelPlanHandlerPost(t, "/api/v1/channel/update", updateChannel, body))
		rev = updated.ConfigRevision
		assertDraft(label+" response", updated, wantType)
		readback, err := op.ChannelGet(created.ID, ctx)
		if err != nil {
			t.Fatalf("%s: read channel: %v", label, err)
		}
		assertDraft(label+" readback", *readback, wantType)
		return updated
	}
	switchType(2, "anthropic switch")
	switchType(8, "dedicated decisions switch")
	switchType(1, "switch back")

	clearBody := map[string]any{
		"id":                       created.ID,
		"expected_revision":        rev,
		"selected_models":          []string{},
		"model_mapping":            map[string]string{},
		"model_mapping_alias_only": []string{},
		"discovered_models":        []string{},
		"capabilities":             []string{},
	}
	cleared := decodeChannel(channelPlanHandlerPost(t, "/api/v1/channel/update", updateChannel, clearBody))
	assertEmpty := func(label string, ch model.Channel) {
		t.Helper()
		if ch.SelectedModels == nil || len(ch.SelectedModels) != 0 {
			t.Fatalf("%s: selected_models = %#v, want non-nil empty", label, ch.SelectedModels)
		}
		if ch.Model != "" || ch.CustomModel != "" {
			t.Fatalf("%s: legacy model fields = %q/%q, want empty", label, ch.Model, ch.CustomModel)
		}
		if ch.DiscoveredModels == nil || len(ch.DiscoveredModels) != 0 {
			t.Fatalf("%s: discovered_models = %#v, want non-nil empty", label, ch.DiscoveredModels)
		}
		if ch.ModelMapping == nil || len(ch.ModelMapping) != 0 {
			t.Fatalf("%s: model_mapping = %#v, want non-nil empty", label, ch.ModelMapping)
		}
		if ch.ModelMappingAliasOnly == nil || len(ch.ModelMappingAliasOnly) != 0 {
			t.Fatalf("%s: model_mapping_alias_only = %#v, want non-nil empty", label, ch.ModelMappingAliasOnly)
		}
		if ch.Capabilities == nil || len(ch.Capabilities) != 0 {
			t.Fatalf("%s: capabilities = %#v, want non-nil empty", label, ch.Capabilities)
		}
	}
	assertEmpty("explicit empty response", cleared)
	clearedStored, err := op.ChannelGet(created.ID, ctx)
	if err != nil {
		t.Fatalf("read cleared channel: %v", err)
	}
	assertEmpty("explicit empty readback", *clearedStored)
}
