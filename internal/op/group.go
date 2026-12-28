package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

// The model pool (groups/group_items tables, CRUD, and cache) has been removed in
// favour of the access-plan canvas. What remains here is the served-model listing
// (for /v1/models and friends) and the runtime fallback that resolves a request
// model to its enabled channels when no access-plan rule covers it.

func GroupListModelForAPIKey(apiKeyID int, ctx context.Context) ([]string, error) {
	models, seen := channelServedModelNames()
	routeModels, err := AccessPlanRouteModelsForAPIKey(apiKeyID, ctx)
	if err != nil {
		return nil, err
	}
	for _, modelName := range routeModels {
		modelName = model.CleanOneMillionCapabilityModelName(modelName)
		key := strings.ToLower(modelName)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		models = append(models, modelName)
	}
	sort.Strings(models)
	return models, nil
}

func GroupListModelForAPIKeyPlan(apiKeyID int, headerPlan string, ctx context.Context) ([]string, error) {
	if strings.TrimSpace(headerPlan) == "" {
		return GroupListModelForAPIKey(apiKeyID, ctx)
	}

	models, seen := channelServedModelNames()
	plan, err := AccessPlanSelect(apiKeyID, headerPlan, ctx)
	if err != nil {
		return nil, err
	}
	routeModels := AccessPlanRouteModelsForPlan(plan)
	for _, modelName := range routeModels {
		modelName = model.CleanOneMillionCapabilityModelName(modelName)
		key := strings.ToLower(modelName)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		models = append(models, modelName)
	}
	sort.Strings(models)
	return models, nil
}

func GroupGetEnabledMap(name string, ctx context.Context) (model.Group, error) {
	// Resolve before smart routing, sticky selection and reservations. Recheck
	// current channel eligibility when promoting the private raw candidates.
	group, err := groupFallbackFromChannels(name)
	if err != nil {
		return model.Group{}, err
	}
	items := group.Items[:0]
	for _, item := range group.Items {
		ch, ok := channelCache.Get(item.ChannelID)
		if !ok || !ch.Enabled {
			continue
		}
		wire, ok := channelWireModel(ch, item.ModelName)
		if !ok {
			continue
		}
		item.ModelName, item.UpstreamResolved = wire, true
		item.ChannelCredentialGeneration = ch.CredentialGeneration
		item.ChannelKeyGenerations = make(map[int]int, len(ch.Keys))
		for _, key := range ch.Keys {
			if key.ID != 0 {
				item.ChannelKeyGenerations[key.ID] = key.CredentialGeneration
			}
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return model.Group{}, fmt.Errorf("model not found")
	}
	group.Items = items
	return group, nil
}

// GroupItemsOfType filters only authorized candidates, independent of key health.
func GroupItemsOfType(items []model.GroupItem, typ model.ChannelType) []model.GroupItem {
	var matches []model.GroupItem
	for _, item := range items {
		if ch, ok := channelCache.Get(item.ChannelID); ok && ch.Enabled && ch.Type == typ {
			matches = append(matches, item)
		}
	}
	return matches
}

// channelServedModelNames returns every client-facing model name currently served by
// an enabled channel: plainly selected models plus model_mapping aliases whose mapped
// upstream is itself selected. This is the served set the /v1/models listing starts
// from; callers layer access-plan route targets on top.
func channelServedModelNames() ([]string, map[string]struct{}) {
	models := []string{}
	seen := make(map[string]struct{})
	for _, ch := range channelCache.GetAll() {
		if !ch.Enabled {
			continue
		}
		for key, served := range channelServedModels(ch) {
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			models = append(models, served.request)
		}
	}
	return models, seen
}

// groupFallbackFromChannels builds the model-pool-free fallback Group for a request
// model that no access-plan rule covers: every currently-enabled channel that serves
// the model becomes a candidate, respecting the channel's own priority. Each item
// keeps the request name until GroupGetEnabledMap freezes its wire value.
// Mode stays 0 so the fleet-wide route_mode_override governs routing.
func groupFallbackFromChannels(name string) (model.Group, error) {
	clean := model.CleanOneMillionCapabilityModelName(name)
	if clean == "" {
		return model.Group{}, fmt.Errorf("model not found")
	}

	items := make([]model.GroupItem, 0)
	for _, ch := range channelCache.GetAll() {
		if !ch.Enabled || !channelServesModel(ch, clean) {
			continue
		}
		keyGenerations := make(map[int]int, len(ch.Keys))
		for _, key := range ch.Keys {
			if key.ID != 0 {
				keyGenerations[key.ID] = key.CredentialGeneration
			}
		}
		items = append(items, model.GroupItem{
			ChannelID:                   ch.ID,
			ModelName:                   clean,
			Priority:                    ch.Priority,
			Weight:                      1,
			RoutingWeight:               1,
			ChannelCredentialGeneration: ch.CredentialGeneration,
			ChannelKeyGenerations:       keyGenerations,
		})
	}
	if len(items) == 0 {
		return model.Group{}, fmt.Errorf("model not found")
	}

	// Deterministic candidate order: channel priority asc, then channel ID asc. The
	// relay's enrich step re-reads ChannelPriority from the channel, so this only sets
	// the same value as the secondary key for fail-first ordering.
	sort.Slice(items, func(i, j int) bool {
		if items[i].Priority != items[j].Priority {
			return items[i].Priority < items[j].Priority
		}
		return items[i].ChannelID < items[j].ChannelID
	})

	return model.Group{Name: clean, Items: items}, nil
}

type servedModel struct{ request, upstream string }

// The selected set is the authorization boundary, not the visible set: hiding
// an original must never make a valid mapping to it disappear.
func channelServedModels(ch model.Channel) map[string]servedModel {
	selected := model.ChannelSelectedModelNames(ch)
	allowed := normalizeRouteChannelModels(selected...)
	hidden := model.ChannelHiddenOriginalModelSet(&ch)
	served := make(map[string]servedModel, len(allowed))
	for _, name := range selected {
		key := strings.ToLower(name)
		if _, hide := hidden[key]; !hide {
			served[key] = servedModel{name, name}
		}
	}
	aliases := make([]string, 0, len(ch.ModelMapping))
	for raw := range ch.ModelMapping {
		aliases = append(aliases, model.CleanOneMillionCapabilityModelName(raw))
	}
	// Smaller valid spellings win folded collisions on newly created rules.
	sort.Sort(sort.Reverse(sort.StringSlice(aliases)))
	for _, alias := range aliases {
		mapped, ok := model.ModelMappingLookup(ch.ModelMapping, alias)
		if !ok {
			continue
		}
		wire := model.CleanOneMillionCapabilityModelName(mapped)
		if _, ok := allowed[strings.ToLower(wire)]; !ok {
			continue
		}
		key := strings.ToLower(alias)
		if _, hide := hidden[key]; hide && strings.EqualFold(alias, wire) {
			continue
		}
		served[key] = servedModel{alias, wire}
	}
	return served
}

// Resolve the actual spelling, not some other valid alias in its folded group.
// ChannelRequestNames returns the exact public request names this channel serves,
// keyed by normalized request name. Keep aliases in sync with route selection.
func ChannelRequestNames(ch model.Channel) map[string]string {
	served := channelServedModels(ch)
	names := make(map[string]string, len(served))
	for key, item := range served {
		names[key] = item.request
	}
	return names
}

func channelWireModel(ch model.Channel, request string) (string, bool) {
	wire := request
	if mapped, ok := model.ModelMappingLookup(ch.ModelMapping, request); ok {
		wire = model.CleanOneMillionCapabilityModelName(mapped)
	}
	if strings.EqualFold(wire, request) {
		if _, hidden := model.ChannelHiddenOriginalModelSet(&ch)[strings.ToLower(request)]; hidden {
			return "", false
		}
	}
	for _, selected := range model.ChannelSelectedModelNames(ch) {
		if strings.EqualFold(selected, wire) {
			return wire, true
		}
	}
	return "", false
}

func channelServesModel(ch model.Channel, clean string) bool {
	_, ok := channelWireModel(ch, clean)
	return ok
}
