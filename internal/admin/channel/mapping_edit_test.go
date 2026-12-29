package channel

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func mappingEditFixture() *model.Channel {
	return &model.Channel{
		ID:                    17,
		ConfigRevision:        6,
		Type:                  model.ChannelTypeOpenAIChat,
		Enabled:               true,
		SelectedModels:        []string{"alpha", "studio/beta:2", "delta"},
		DiscoveredModels:      []string{"catalog-only"},
		ModelMapping:          map[string]string{"chat": "alpha", "backup": "delta"},
		ModelMappingAliasOnly: []string{"backup"},
	}
}

func mappingEditStub(ch *model.Channel) mappingEditor {
	return mappingEditor{get: func(int, context.Context) (*model.Channel, error) { return ch, nil }}
}

func TestMappingEditSinglePatch(t *testing.T) {
	ctx := context.Background()
	ch := mappingEditFixture()
	reads, writes := 0, 0
	e := mappingEditor{
		get: func(id int, got context.Context) (*model.Channel, error) {
			reads++
			if id != ch.ID || got != ctx {
				t.Fatal("wrong channel or context")
			}
			return ch, nil
		},
		update: func(got context.Context, req *model.ChannelUpdateRequest) (*model.Channel, error) {
			writes++
			want := &model.ChannelUpdateRequest{
				ID:               17,
				ExpectedRevision: &ch.ConfigRevision,
				ModelMapping:     &map[string]string{"chat": "studio/beta:2", "backup": "delta"},
			}
			if got != ctx || !reflect.DeepEqual(req, want) {
				t.Fatalf("unexpected patch: %+v", req)
			}
			delete(*req.ModelMapping, "backup") // Even a mutating writer cannot change the snapshot.
			return &model.Channel{ID: 17, ConfigRevision: 7}, nil
		},
	}
	p, err := e.preview(ctx, 17, "chat", "studio/beta:2")
	want := MappingEdit{ChannelID: 17, Revision: 6, Client: "chat", Before: "alpha", After: "studio/beta:2"}
	if err != nil || p != want || reads != 1 || writes != 0 || !reflect.DeepEqual(ch, mappingEditFixture()) {
		t.Fatalf("preview = %+v, %v; reads=%d writes=%d", p, err, reads, writes)
	}
	rev, pending, err := e.apply(ctx, p)
	if err != nil || rev != 7 || pending || reads != 2 || writes != 1 || !reflect.DeepEqual(ch, mappingEditFixture()) {
		t.Fatalf("apply = %d, %t, %v; reads=%d writes=%d", rev, pending, err, reads, writes)
	}
}

func TestMappingEditAliasOnlyWithUnchangedVisibility(t *testing.T) {
	ch := mappingEditFixture()
	ch.SelectedModels = nil
	ch.Model, ch.CustomModel = "alpha, delta", "studio/beta:2"
	ch.ModelMapping["keep-a"], ch.ModelMapping["keep-b"] = "alpha", "studio/beta:2"
	ch.ModelMappingAliasOnly = []string{"chat", "backup", "keep-a", "keep-b"}
	e := mappingEditStub(ch)
	p, err := e.preview(context.Background(), 17, "chat", "studio/beta:2")
	if err != nil || !p.AliasOnly {
		t.Fatalf("stable hidden originals: %+v, %v", p, err)
	}
	e.update = func(_ context.Context, req *model.ChannelUpdateRequest) (*model.Channel, error) {
		if req.ModelMappingAliasOnly != nil || (*req.ModelMapping)["keep-a"] != "alpha" || (*req.ModelMapping)["keep-b"] != p.After {
			t.Fatal("alias switches or neighboring mappings modified")
		}
		return &model.Channel{ConfigRevision: 7}, nil
	}
	if _, _, err := e.apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

func TestMappingEditRejectsInvalidRoutes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client string
		after  string
		change func(*model.Channel)
	}{
		{"missing", "missing", "delta", nil},
		{"selected but not mapped", "alpha", "delta", nil},
		{"wrong case", "Chat", "delta", nil},
		{"same", "chat", "alpha", nil},
		{"same folded", "chat", "ALPHA", nil},
		{"unknown", "chat", "unknown", nil},
		{"catalog only", "chat", "catalog-only", nil},
		{"another alias", "chat", "backup", nil},
		{"wrong target spelling", "chat", "Delta", nil},
		{"folded client", "chat", "delta", func(ch *model.Channel) { ch.ModelMapping["CHAT"] = "delta" }},
		{"normalized client", "chat", "delta", func(ch *model.Channel) { ch.ModelMapping["chat[1m]"] = "delta" }},
		{"lowercase collision", "i", "delta", func(ch *model.Channel) {
			ch.ModelMapping["i"], ch.ModelMapping["\u0130"] = "alpha", "delta"
		}},
		{"folded upstream", "chat", "delta", func(ch *model.Channel) { ch.SelectedModels = append(ch.SelectedModels, "DELTA") }},
		{"normalizes other row", "chat", "delta", func(ch *model.Channel) { ch.ModelMapping[" padded"] = "alpha" }},
		{"drops switch", "chat", "delta", func(ch *model.Channel) { ch.ModelMappingAliasOnly = []string{"gone"} }},
		{"reveals alpha", "chat", "delta", func(ch *model.Channel) { ch.ModelMappingAliasOnly = []string{"backup", "chat"} }},
		{"hides beta", "chat", "studio/beta:2", func(ch *model.Channel) {
			ch.ModelMapping["keep-a"] = "alpha"
			ch.ModelMappingAliasOnly = []string{"backup", "chat", "keep-a"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := mappingEditFixture()
			if tc.change != nil {
				tc.change(ch)
			}
			p, err := mappingEditStub(ch).preview(context.Background(), ch.ID, tc.client, tc.after)
			if !errors.Is(err, ErrMappingInvalid) || p != (MappingEdit{}) {
				t.Fatalf("preview = %+v, %v", p, err)
			}
		})
	}
	for _, typ := range []model.ChannelType{model.ChannelTypeOpenAIEmbedding, model.ChannelTypeSystemOne,
		model.ChannelTypeOpenAIDecisions, model.ChannelTypeOpenAIModeration, 4, 99} {
		ch := mappingEditFixture()
		ch.Type = typ
		if _, err := mappingEditStub(ch).preview(context.Background(), ch.ID, "chat", "delta"); !errors.Is(err, ErrMappingInvalid) {
			t.Errorf("accepted non-chat type %d: %v", typ, err)
		}
	}
}

func TestMappingEditRejectsUnsafeNamesWithoutEcho(t *testing.T) {
	for _, name := range []string{"", " chat", "alpha\n", "a\rb", "x\u2028y", "https://example.invalid/v1", "//example.invalid",
		"sk-synthetic", "SK-SYNTHETIC", "provider/ghp_synthetic", "Bearer synthetic", "token:test", "data:text/plain",
		"provider/xoxb-synthetic", strings.Repeat("a", 32), strings.Repeat("Z9", 20)} {
		for field := 0; field < 3; field++ {
			ch := mappingEditFixture()
			client, after := "chat", "delta"
			switch field {
			case 0:
				client = name
				ch.ModelMapping[name] = "alpha"
			case 1:
				ch.ModelMapping[client] = name
			case 2:
				after = name
				ch.SelectedModels = append(ch.SelectedModels, name)
			}
			p, err := mappingEditStub(ch).preview(context.Background(), ch.ID, client, after)
			if err != ErrMappingInvalid || p != (MappingEdit{}) {
				t.Errorf("unsafe input in field %d: %+v, %v", field, p, err)
			}
		}
	}
}

func TestMappingEditReadFailures(t *testing.T) {
	ctx := context.Background()
	if _, err := PreviewMapping(ctx, 0, "chat", "delta"); !errors.Is(err, ErrMappingInvalid) {
		t.Fatalf("invalid channel ID: %v", err)
	}
	e := mappingEditor{get: func(int, context.Context) (*model.Channel, error) {
		return nil, errors.New("private channel details")
	}}
	p, err := e.preview(ctx, 17, "chat", "delta")
	if err != ErrMappingInvalid || p != (MappingEdit{}) {
		t.Fatalf("preview read failure: %+v, %v", p, err)
	}
	p = MappingEdit{ChannelID: 17, Revision: 6, Client: "chat", Before: "alpha", After: "delta"}
	if rev, pending, err := e.apply(ctx, p); err != ErrMappingInvalid || rev != 0 || pending {
		t.Fatalf("apply read failure: %d, %t, %v", rev, pending, err)
	}
}

func TestMappingEditApplyRechecksSnapshot(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(*model.Channel, *MappingEdit)
		want   error
	}{
		{"other config changed", func(ch *model.Channel, _ *MappingEdit) { ch.ConfigRevision++ }, ErrMappingStale},
		{"value changed", func(ch *model.Channel, _ *MappingEdit) { ch.ModelMapping["chat"] = "ALPHA" }, ErrMappingStale},
		{"deleted", func(ch *model.Channel, _ *MappingEdit) { delete(ch.ModelMapping, "chat") }, ErrMappingStale},
		{"alias switch", func(ch *model.Channel, _ *MappingEdit) { ch.ModelMappingAliasOnly = []string{"chat"} }, ErrMappingStale},
		{"changed target", func(_ *model.Channel, p *MappingEdit) { p.After = "catalog-only" }, ErrMappingInvalid},
		{"unsafe target", func(_ *model.Channel, p *MappingEdit) { p.After = "sk-synthetic" }, ErrMappingInvalid},
		{"changed type", func(ch *model.Channel, _ *MappingEdit) { ch.Type = model.ChannelTypeSystemOne }, ErrMappingInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := mappingEditFixture()
			e := mappingEditStub(ch) // No update stub: a write is never allowed here.
			p, err := e.preview(ctx, ch.ID, "chat", "studio/beta:2")
			if err != nil {
				t.Fatal(err)
			}
			tc.change(ch, &p)
			if rev, pending, err := e.apply(ctx, p); rev != 0 || pending || !errors.Is(err, tc.want) {
				t.Fatalf("apply = %d, %t, %v", rev, pending, err)
			}
		})
	}
}

func TestMappingEditWriteOutcomes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		result  *model.Channel
		err     error
		wantErr error
	}{
		{"pending", &model.Channel{ConfigRevision: 1, SyncPending: true, SyncMessage: "private"}, nil, nil},
		{"old cache pending", &model.Channel{SyncPending: true}, nil, nil},
		{"committed sentinel", nil, fmt.Errorf("private: %w", op.ErrChannelSyncPending), nil},
		{"concurrent write", nil, fmt.Errorf("private: %w", op.ErrChannelRevisionConflict), ErrMappingStale},
		{"storage error", nil, errors.New("private"), ErrMappingInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := mappingEditFixture()
			ch.ConfigRevision = 0 // Legacy revision is still a required CAS precondition.
			e := mappingEditStub(ch)
			writes := 0
			e.update = func(_ context.Context, req *model.ChannelUpdateRequest) (*model.Channel, error) {
				writes++
				if req.ExpectedRevision == nil || *req.ExpectedRevision != 0 {
					t.Fatal("missing legacy precondition")
				}
				return tc.result, tc.err
			}
			p, err := e.preview(ctx, ch.ID, "chat", "delta")
			if err != nil {
				t.Fatal(err)
			}
			rev, pending, err := e.apply(ctx, p)
			if writes != 1 || err != tc.wantErr || pending != (tc.wantErr == nil) || (pending && rev != 1) || (!pending && rev != 0) {
				t.Fatalf("apply = %d, %t, %v; writes=%d", rev, pending, err, writes)
			}
		})
	}
}
