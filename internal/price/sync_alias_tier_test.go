package price

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func setupAliasPriceSync(t *testing.T, channels ...model.Channel) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "alias.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range channels {
		ch.Enabled = true
		if err := op.ChannelCreate(&ch, t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSyncSelectedAliases(t *testing.T) {
	setupAliasPriceSync(t, model.Channel{
		Name: "first", SelectedModels: []string{"Wire", "C"}, DiscoveredModels: []string{"stale"},
		ModelMapping: map[string]string{
			"决策/alias": "wire", "prefix:alias": "WIRE", "prefix:ALIAS": "Wire", "x/y/alias": "wire[1m]",
			"cross": "second-wire", "inactive": "stale", "A": "B", "B": "C", "custom": "wire",
		},
		ModelMappingAliasOnly: []string{"决策/alias"},
	}, model.Channel{Name: "second", Model: "second-wire"})
	ctx := t.Context()
	got, err := channelModelNames(ctx)
	want := []string{"b", "c", "custom", "prefix:alias", "second-wire", "wire", "x/y/alias", "决策/alias"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("candidate models: %q, want %q (%v)", got, want, err)
	}
	zero := func(string) (model.LLMPrice, bool) { return model.LLMPrice{PerCall: 3}, true }
	preview, err := buildPreview(ctx, zero, time.Time{})
	if err != nil || preview.Total != len(want) || preview.NoLibrary != preview.Total || len(preview.Items) != 0 {
		t.Fatalf("zero library: %+v %v", preview, err)
	}
	if _, err := applyLocked(ctx, []SyncApplyChange{{Name: "custom"}}, zero); !errors.Is(err, op.ErrLLMPriceConflict) {
		t.Fatalf("zero quote accepted: %v", err)
	}
	if _, exists := op.LLMGetInfo("custom"); exists {
		t.Fatal("zero alias placeholder created")
	}
}

func TestAliasRefreshTwice(t *testing.T) {
	const short, alias, other = "sync-test-short", "test/sync-test-short", "test:sync-test-short"
	setupAliasPriceSync(t, model.Channel{
		Name: "alias", SelectedModels: []string{"wire"},
		ModelMapping: map[string]string{alias: "wire", other: "wire"},
	})
	ctx := t.Context()
	// Publish snapshots, not network requests. Only the approved full name may
	// be written. The unselected short name must never be merged on its behalf.
	fetchMu.Lock()
	old := latestLibrary
	fetchMu.Unlock()
	t.Cleanup(func() {
		fetchMu.Lock()
		latestLibrary = old
		fetchMu.Unlock()
		SetLLMPrice(alias, model.LLMPrice{})
		SetLLMPrice(other, model.LLMPrice{})
		SetLLMPrice(short, model.LLMPrice{})
	})
	if err := op.LLMCreate(model.LLMInfo{Name: alias, Source: model.LLMSourceLibrary, LLMPrice: model.LLMPrice{PerCall: .25}}, ctx); err != nil {
		t.Fatal(err)
	}
	apply := func(lib map[string]model.LLMPrice, want float64) SyncApplyChange {
		t.Helper()
		fetchMu.Lock()
		latestLibrary = lib
		fetchMu.Unlock()
		preview, err := buildPreview(ctx, LatestLibraryPrice, time.Time{})
		if err != nil || len(preview.Items) != 2 {
			t.Fatalf("preview: %+v %v", preview, err)
		}
		var change SyncApplyChange
		for _, it := range preview.Items {
			if it.Name == alias {
				change = SyncApplyChange{Name: it.Name, Current: it.Current, Exists: it.Exists, Source: it.Source, Next: it.Next}
			}
		}
		if change.Next.Input != want {
			t.Fatalf("quote shadowed: %+v, want %v", change, want)
		}
		if _, err := Apply(ctx, []SyncApplyChange{change}); err != nil {
			t.Fatal(err)
		}
		if p, ok := op.LLMGetInfo(alias); !ok || p.Input != want || p.PerCall != .25 {
			t.Fatalf("applied price: %+v", p)
		}
		if _, ok := CatalogPrice(short); ok {
			t.Fatal("unselected short name published")
		}
		if _, ok := op.LLMGetInfo(other); ok {
			t.Fatal("unselected alias written")
		}
		return change
	}
	stale := apply(map[string]model.LLMPrice{short: {Input: 2}}, 2)
	if _, ok := CatalogPrice(alias); ok {
		t.Fatal("derived quote published as native")
	}
	apply(map[string]model.LLMPrice{short: {Input: 3}}, 3)
	if _, err := Apply(ctx, []SyncApplyChange{stale}); !errors.Is(err, op.ErrLLMPriceConflict) {
		t.Fatalf("stale price accepted: %v", err)
	}
	apply(map[string]model.LLMPrice{alias: {Input: 7}, short: {Input: 4}}, 7)
	if native, ok := CatalogPrice(alias); !ok || native.Input != 7 {
		t.Fatalf("native quote not published: %+v", native)
	}
}

func TestHoldFirstSchedule(t *testing.T) {
	base := SyncPrice{Input: 2}
	first := SyncPrice{Input: 2, ContextRates: []model.ContextRate{{Over: 272000, LLMPrice: model.LLMPrice{Input: 4}}}}
	big := first
	big.Input = 3.1
	if first.llm().ForPrompt(272001).Input != 2 {
		t.Fatal("unverified schedule activated")
	}
	for _, tc := range []struct {
		current, next SyncPrice
		hold, want    bool
	}{
		{SyncPrice{}, first, true, false},
		{base, first, true, false},
		{base, big, true, true},
		{base, big, false, false},
		{first, big, false, true},
		{first, base, false, true},
	} {
		it := SyncItem{Current: tc.current, Next: tc.next, TierChange: true, Big: IsBigChange(tc.current.llm(), tc.next.llm())}
		if got := holdSyncItem(it, tc.hold); got != tc.want {
			t.Fatalf("hold=%v want %v: %+v", got, tc.want, it)
		}
	}
}

func TestLimitAmbiguousAlias(t *testing.T) {
	native := ModelLimit{Context: 1050000, Input: 920000, Output: 130000}
	other := ModelLimit{Context: 200000, Input: 150000, Output: 50000}
	live := indexLimits(map[string]ModelLimit{
		"openai/gpt-6-luna": native, "other/gpt-6-luna": other, "openai/shared": native, "other/shared": other,
	})
	for _, alias := range []string{"决策/gpt-6-luna", "gpt:gpt-6-luna"} {
		if got, source := resolveDisplayLimit(alias, live, nil); got != native || source != "models.dev" {
			t.Fatalf("%s: %+v %s", alias, got, source)
		}
	}
	if got, source := resolveDisplayLimit("other:gpt-6-luna", nil, live); got != other || source != "snapshot" {
		t.Fatalf("qualified limit: %+v %s", got, source)
	}
	if got, source := resolveDisplayLimit("unknown/shared", live, nil); got.Context != 0 || source != "estimate" {
		t.Fatalf("guessed ambiguous vendor: %+v %s", got, source)
	}
}
