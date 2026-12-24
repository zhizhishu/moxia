package batchimage

import (
	"encoding/json"
	"strings"
)

type batchUsage struct {
	Prompt     *int `json:"promptTokenCount"`
	Candidates *int `json:"candidatesTokenCount"`
	Thoughts   int  `json:"thoughtsTokenCount"`
	Cached     int  `json:"cachedContentTokenCount"`
	Details    []struct {
		Modality string `json:"modality"`
		Tokens   int    `json:"tokenCount"`
	} `json:"candidatesTokensDetails"`
}

// Provider cost and customer tariff are different: configured/free batch
// prices are frozen at admission, not overwritten by standard token prices.
func (u *batchUsage) banana3BatchCost() (float64, bool) {
	if u == nil || u.Prompt == nil || u.Candidates == nil || *u.Prompt < 0 || *u.Candidates < 0 || u.Thoughts < 0 || u.Cached != 0 || len(u.Details) == 0 {
		return 0, false
	}
	text, image := 0, 0
	for _, d := range u.Details {
		if d.Tokens < 0 || d.Tokens > *u.Candidates-text-image {
			return 0, false
		}
		switch strings.ToUpper(d.Modality) {
		case "TEXT":
			text += d.Tokens
		case "IMAGE":
			image += d.Tokens
		default:
			return 0, false
		}
	}
	if text+image != *u.Candidates {
		return 0, false
	}
	return (0.75*float64(*u.Prompt) + 3.75*(float64(text)+float64(u.Thoughts)) + 15*float64(image)) / 1e6, true
}

type batchIndexTotals struct {
	limits               map[string]int
	billable             int
	providerUSD          float64
	withCost, successful int
}

func newIndexTotals(raw string) batchIndexTotals {
	var snapshot struct {
		Items []struct {
			ID    string `json:"custom_id"`
			Count int    `json:"output_count"`
		} `json:"items"`
	}
	_ = json.Unmarshal([]byte(raw), &snapshot)
	t := batchIndexTotals{limits: map[string]int{}}
	for _, item := range snapshot.Items {
		t.limits[strings.TrimSpace(item.ID)] = item.Count
	}
	return t
}

func (t *batchIndexTotals) add(id, model, task string, result ParsedResult) int {
	t.successful++
	units := 0
	hasVector := false
	for _, image := range result.Images {
		if image.MimeType == "image/svg+xml" {
			hasVector = true
		}
	}
	for _, image := range result.Images {
		// For SVG_LAYERING, the accompanying PNG is the free composite
		// preview when upstream gives no explicit artifact role.
		if strings.EqualFold(image.Role, "PREVIEW") || (task == "SVG_LAYERING" && hasVector && image.Role == "" && image.MimeType == "image/png") {
			continue
		}
		units++
	}
	units = min(units, requestedUnits(SubmitItem{OutputCount: t.limits[id]}, task))
	t.billable += units
	if !strings.EqualFold(strings.TrimPrefix(model, "google/"), "gemini-nano-banana-3") {
		return units
	}
	if cost, ok := result.Usage.banana3BatchCost(); ok {
		t.providerUSD += cost
		t.withCost++
	}
	return units
}

func (t batchIndexTotals) snapshot(raw string) (string, error) {
	request := map[string]json.RawMessage{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &request); err != nil {
			return "", err
		}
		if request == nil {
			request = map[string]json.RawMessage{}
		}
	}
	request["indexed_billable_images"], _ = json.Marshal(t.billable)
	if t.successful > 0 && t.withCost == t.successful {
		request["batch_provider_usage_usd"], _ = json.Marshal(t.providerUSD)
	}
	encoded, err := json.Marshal(request)
	return string(encoded), err
}
