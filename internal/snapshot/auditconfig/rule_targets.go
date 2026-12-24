package auditconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// RuleTargets is a union of positive IDs, never a wildcard. Only an omitted
// targets field denotes a rule governed by the existing shared audit scope.
type RuleTargets struct {
	UserIDs    []int `json:"user_ids,omitempty"`
	PlanIDs    []int `json:"plan_ids,omitempty"`
	ChannelIDs []int `json:"channel_ids,omitempty"`
}

// Decode through a value, not a pointer: encoding/json otherwise silently
// maps an explicit null to nil, turning a targeted rule into a shared one.
type targetOption struct{ value *RuleTargets }

func (o *targetOption) UnmarshalJSON(raw []byte) error {
	if o.value != nil {
		return fmt.Errorf("duplicate rule targets")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return fmt.Errorf("rule targets must be a nonempty object")
	}
	t := &RuleTargets{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		var ids *[]int
		switch key {
		case "user_ids":
			ids = &t.UserIDs
		case "plan_ids":
			ids = &t.PlanIDs
		case "channel_ids":
			ids = &t.ChannelIDs
		default:
			return fmt.Errorf("unknown rule targets dimension %q", key)
		}
		if *ids != nil {
			return fmt.Errorf("duplicate rule targets dimension %q", key)
		}
		if err := d.Decode(ids); err != nil || len(*ids) == 0 {
			return fmt.Errorf("rule targets.%s must be a nonempty list of positive integers", key)
		}
		for _, id := range *ids {
			if id <= 0 {
				return fmt.Errorf("rule targets.%s must only contain positive integers", key)
			}
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	if t.UserIDs == nil && t.PlanIDs == nil && t.ChannelIDs == nil {
		return fmt.Errorf("rule targets must contain at least one positive ID")
	}
	o.value = t
	return nil
}

type errorOption string

func (o *errorOption) UnmarshalJSON(raw []byte) error {
	if *o != "" {
		return fmt.Errorf("duplicate rule on_error")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || (value != "allow" && value != "block") {
		return fmt.Errorf("rule on_error must be allow or block")
	}
	*o = errorOption(value)
	return nil
}
