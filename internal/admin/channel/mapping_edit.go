package channel

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

var (
	ErrMappingInvalid = errors.New("invalid channel mapping edit")
	ErrMappingStale   = errors.New("channel mapping edit is stale")
)

// MappingEdit binds a single client name to the configuration seen at preview.
type MappingEdit struct {
	ChannelID int
	Revision  int
	Client    string
	Before    string
	After     string
	AliasOnly bool
}

type mappingEditor struct {
	get    func(int, context.Context) (*model.Channel, error)
	update func(context.Context, *model.ChannelUpdateRequest) (*model.Channel, error)
}

// InspectMapping returns one confirmed public mapping and a short, filtered
// list of selected models so the assistant need not guess a provider name.
// Unrelated mappings, channel secrets, raw endpoints and catalog-only models
// are never returned. PreviewMapping validates the chosen target independently.
func InspectMapping(ctx context.Context, id int, client string) (MappingEdit, []string, error) {
	if id <= 0 || !validMappingName(client) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	ch, err := op.ChannelGet(id, ctx)
	if err != nil || ch == nil || ch.ID != id || !outbound.IsChatChannelType(ch.Type) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	before := ch.ModelMapping[client]
	if !validMappingName(before) || op.ChannelRequestNames(*ch)[strings.ToLower(client)] != client {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	var options []string
	for _, name := range model.ChannelSelectedModelNames(*ch) {
		if validMappingName(name) && name != before {
			options = append(options, name)
		}
		if len(options) >= 16 {
			break
		}
	}
	return MappingEdit{ChannelID: id, Revision: ch.ConfigRevision, Client: client, Before: before, AliasOnly: slices.Contains(ch.ModelMappingAliasOnly, client)}, options, nil
}

// PreviewMapping does not change the channel or probe the upstream.
func PreviewMapping(ctx context.Context, channelID int, client, after string) (MappingEdit, error) {
	return mappingEditor{get: op.ChannelGet}.preview(ctx, channelID, client, after)
}

// ApplyMapping returns syncPending separately: a pending sync is a committed write.
func ApplyMapping(ctx context.Context, proposal MappingEdit) (revision int, syncPending bool, err error) {
	return mappingEditor{get: op.ChannelGet, update: Update}.apply(ctx, proposal)
}

func (e mappingEditor) load(ctx context.Context, id int, client, after string) (*model.Channel, error) {
	if ctx == nil || id <= 0 || !validMappingName(client) || !validMappingName(after) {
		return nil, ErrMappingInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch, err := e.get(id, ctx)
	if err != nil || ch == nil || ch.ID != id {
		return nil, ErrMappingInvalid
	}
	return ch, nil
}

func (e mappingEditor) preview(ctx context.Context, id int, client, after string) (MappingEdit, error) {
	ch, err := e.load(ctx, id, client, after)
	if err != nil {
		return MappingEdit{}, err
	}
	edit, _, err := prepareMapping(ch, client, after)
	return edit, err
}

func (e mappingEditor) apply(ctx context.Context, p MappingEdit) (int, bool, error) {
	if p.Revision < 0 || !validMappingName(p.Before) {
		return 0, false, ErrMappingInvalid
	}
	ch, err := e.load(ctx, p.ChannelID, p.Client, p.After)
	if err != nil {
		return 0, false, err
	}
	if ch.ConfigRevision != p.Revision || ch.ModelMapping[p.Client] != p.Before ||
		slices.Contains(ch.ModelMappingAliasOnly, p.Client) != p.AliasOnly {
		return 0, false, ErrMappingStale
	}
	_, mapping, err := prepareMapping(ch, p.Client, p.After)
	if err != nil {
		return 0, false, err
	}
	// Omit alias switches: Update retains them from the CAS-locked row.
	req := &model.ChannelUpdateRequest{ID: p.ChannelID, ExpectedRevision: &p.Revision, ModelMapping: &mapping}
	if err := req.Validate(); err != nil {
		return 0, false, ErrMappingInvalid
	}
	updated, err := e.update(ctx, req)
	switch {
	case errors.Is(err, op.ErrChannelSyncPending):
		return p.Revision + 1, true, nil
	case errors.Is(err, op.ErrChannelRevisionConflict):
		return 0, false, ErrMappingStale
	case err != nil || updated == nil:
		return 0, false, ErrMappingInvalid
	case updated.SyncPending && updated.ConfigRevision <= p.Revision:
		// A failed post-commit refresh can leave the previous cache snapshot.
		return p.Revision + 1, true, nil
	default:
		return updated.ConfigRevision, updated.SyncPending, nil
	}
}
