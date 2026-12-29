package channel

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/xredact"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
)

// Permit provider/model and version tags, not URL syntax, whitespace or control
// characters. Check the stored value too: it will be returned in the preview.
var (
	mappingName   = regexp.MustCompile(`^[\pL\pN_][\pL\pN_.+@:-]*(/[\pL\pN_][\pL\pN_.+@:-]*)*$`)
	mappingUnsafe = regexp.MustCompile(`(?i):/|[a-z0-9]{32,}|(^|[^a-z0-9])` +
		`(sk[-_]|gsk_|gh[pousr]_|github_pat_|hf_|xox[baprs]-|AIza|AKIA|ASIA[0-9A-Z]{16}|` +
		`(bearer|api[_-]?key|token|secret)[:_-]|(key|password|https?|file|data|mailto):|www\.)`)
)

func validMappingName(name string) bool {
	return len(name) <= 256 && mappingName.MatchString(name) &&
		!mappingUnsafe.MatchString(name) && xredact.Secrets(name) == name
}

// Lookup uses EqualFold; public route sets use lowercase keys. Unicode can
// collide under just one of these rules, so both must be unambiguous.
func mappingNamesCollide(a, b string) bool {
	return strings.EqualFold(a, b) || strings.ToLower(a) == strings.ToLower(b)
}

// Check raw spellings before ChannelSelectedModelNames folds duplicates. The
// discovered catalog and mapping keys alone do not authorize an upstream.
func mappingTargetSelected(ch *model.Channel, client, before, after string) bool {
	names := ch.SelectedModels
	if len(names) == 0 {
		names = xstrings.SplitTrimCompact(",", ch.Model, ch.CustomModel)
	}
	found := false
	for _, raw := range names {
		name := model.CleanOneMillionCapabilityModelName(raw)
		for _, ref := range []string{client, before, after} {
			if name != ref && mappingNamesCollide(name, ref) {
				return false
			}
		}
		found = found || name == after
	}
	return found
}

func prepareMapping(ch *model.Channel, client, after string) (MappingEdit, map[string]string, error) {
	before, exists := ch.ModelMapping[client]
	if !exists || ch.ConfigRevision < 0 || !outbound.IsChatChannelType(ch.Type) ||
		!validMappingName(before) || mappingNamesCollide(before, after) ||
		!mappingTargetSelected(ch, client, before, after) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	for key := range ch.ModelMapping {
		if key != client && mappingNamesCollide(model.CleanOneMillionCapabilityModelName(key), client) {
			return MappingEdit{}, nil, ErrMappingInvalid
		}
	}

	// Update normalizes the entire map and its switches. Use its detached copy
	// and reject legacy data that would silently change an unrelated row.
	next := *ch
	next.ModelMapping = model.NormalizeModelMapping(ch.ModelMapping)
	if !maps.Equal(next.ModelMapping, ch.ModelMapping) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	next.ModelMapping[client] = after
	next.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(ch.ModelMappingAliasOnly, next.ModelMapping)
	if !slices.Equal(ch.ModelMappingAliasOnly, next.ModelMappingAliasOnly) ||
		!maps.Equal(model.ChannelHiddenOriginalModelSet(ch), model.ChannelHiddenOriginalModelSet(&next)) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}

	// No second hop: only the exact client row may resolve differently. Check
	// public spellings as well as hidden originals (which may be shadowed).
	oldNames, newNames := op.ChannelRequestNames(*ch), op.ChannelRequestNames(next)
	key := strings.ToLower(client)
	if newNames[key] != client {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	delete(oldNames, key)
	delete(newNames, key)
	if !maps.Equal(oldNames, newNames) {
		return MappingEdit{}, nil, ErrMappingInvalid
	}
	return MappingEdit{
		ChannelID: ch.ID,
		Revision:  ch.ConfigRevision,
		Client:    client,
		Before:    before,
		After:     after,
		AliasOnly: slices.Contains(next.ModelMappingAliasOnly, client),
	}, next.ModelMapping, nil
}
