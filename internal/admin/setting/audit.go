package setting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/snapshot/auditconfig"
)

// ListAuditVersions pairs the two editable values with their own durable
// versions. Do not combine a version read from SQL with an older cached value.
func ListAuditVersions(ctx context.Context, rows []model.Setting) ([]op.AuditSettingSnapshot, error) {
	out := make([]op.AuditSettingSnapshot, 0, len(rows))
	for _, row := range rows {
		item := op.AuditSettingSnapshot{Setting: row}
		if op.VersionedAuditKey(row.Key) {
			var err error
			item, err = op.ReadAuditSetting(ctx, row.Key)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func SaveAudit(ctx context.Context, setting model.Setting, expected string, adminID int) (op.AuditSettingSnapshot, error) {
	return commitAudit(ctx, setting, expected, model.AuditSettingChange{AdminID: adminID, Source: "manual"}, nil)
}

func commitAudit(ctx context.Context, setting model.Setting, expected string, change model.AuditSettingChange, admin *model.User) (op.AuditSettingSnapshot, error) {
	if err := setting.Validate(); err != nil {
		return op.AuditSettingSnapshot{}, &Invalid{Cause: err}
	}
	return op.CommitAuditSetting(ctx, setting, expected, change, admin)
}

type EditableRule struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Instructions string  `json:"instructions"`
	Enabled      bool    `json:"enabled"`
	Action       string  `json:"action"`
	Threshold    float64 `json:"threshold"`
	Scope        string  `json:"scope"`
	Previous     string  `json:"previous_instructions,omitempty"`
}

type RuleOptions struct {
	Revision string         `json:"revision"`
	Rules    []EditableRule `json:"rules"`
}

func auditScope(cfg *auditconfig.Config, rule auditconfig.Rule) string {
	var parts []string
	if !cfg.Enabled || cfg.Scope == "off" || cfg.Decision.Mode == "off" {
		parts = append(parts, "当前总开关或决策阶段关闭")
	}
	if rule.Targets == nil {
		switch strings.ToLower(strings.TrimSpace(cfg.Scope)) {
		case "global":
			parts = append(parts, "全站公共范围")
		case "off", "":
			parts = append(parts, "公共范围关闭")
		default:
			parts = append(parts, "公共指定范围")
		}
		if len(cfg.PlanIDs) > 0 {
			parts = append(parts, fmt.Sprintf("方案 %v", cfg.PlanIDs))
		}
		if len(cfg.ChannelIDs) > 0 {
			parts = append(parts, fmt.Sprintf("渠道 %v", cfg.ChannelIDs))
		}
		if len(cfg.PlanChannels) > 0 {
			parts = append(parts, fmt.Sprintf("方案/渠道 %v", cfg.PlanChannels))
		}
		if len(cfg.ExcludePlanIDs) > 0 {
			parts = append(parts, fmt.Sprintf("排除方案 %v", cfg.ExcludePlanIDs))
		}
		if len(cfg.ExcludeChannelIDs) > 0 {
			parts = append(parts, fmt.Sprintf("排除渠道 %v", cfg.ExcludeChannelIDs))
		}
		if len(cfg.ExcludePlanChannels) > 0 {
			parts = append(parts, fmt.Sprintf("排除方案/渠道 %v", cfg.ExcludePlanChannels))
		}
	} else {
		t := rule.Targets
		if len(t.UserIDs)+len(t.PlanIDs)+len(t.ChannelIDs) == 0 {
			parts = append(parts, "未选择目标")
		} else {
			parts = append(parts, fmt.Sprintf("指定用户 %v、方案 %v、渠道 %v", t.UserIDs, t.PlanIDs, t.ChannelIDs))
		}
	}
	if len(rule.Literals) > 0 {
		parts = append(parts, "不改变本地词条")
	}
	return strings.Join(parts, "；")
}

func EditableAuditRules(ctx context.Context) (RuleOptions, error) {
	snap, err := op.ReadAuditSetting(ctx, model.SettingKeyRequestAudit)
	if err != nil {
		return RuleOptions{}, err
	}
	data := RuleOptions{Revision: snap.Revision, Rules: []EditableRule{}}
	if strings.TrimSpace(snap.Value) == "" {
		return data, nil
	}
	var cfg auditconfig.Config
	if err := json.Unmarshal([]byte(snap.Value), &cfg); err != nil {
		return RuleOptions{}, err
	}
	for _, r := range cfg.Rules {
		if strings.TrimSpace(r.Instructions) == "" {
			continue
		}
		id := strings.TrimSpace(r.ID)
		item := EditableRule{ID: id, Name: r.Name, Enabled: r.Enabled, Threshold: r.Threshold, Action: r.Action, Instructions: r.Instructions, Scope: auditScope(&cfg, r)}
		if snap.Last.Source == "assistant" && snap.Last.RuleID == id {
			item.Previous = snap.Last.PreviousInstructions
		}
		data.Rules = append(data.Rules, item)
	}
	return data, nil
}

var errNotEditable = errors.New("请选择现有的决策规则，并确认修改后的判断说明")

// Do not deserialize the entire config into the current schema and serialize
// it back: fields owned by a newer client must survive a one-field edit.
func replaceInstruction(raw, ruleID, next string) (string, string, error) {
	if ruleID == "" || strings.TrimSpace(next) == "" || !utf8.ValidString(next) || utf8.RuneCountInString(next) > 4000 || strings.ContainsRune(next, '\x00') {
		return "", "", errNotEditable
	}
	if model.ValidateRequestAuditConfig(raw) != nil || !uniqueAuditJSON(json.NewDecoder(strings.NewReader(raw))) {
		return "", "", errNotEditable
	}
	var obj map[string]json.RawMessage
	var rules []map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &obj) != nil || json.Unmarshal(obj["rules"], &rules) != nil {
		return "", "", errNotEditable
	}
	var previous string
	for _, row := range rules {
		var id string
		if json.Unmarshal(row["id"], &id) != nil || strings.TrimSpace(id) != ruleID {
			continue
		}
		if previous != "" || json.Unmarshal(row["instructions"], &previous) != nil || strings.TrimSpace(previous) == "" || previous == next {
			return "", "", errNotEditable
		}
		row["instructions"], _ = json.Marshal(next)
	}
	if previous == "" {
		return "", "", errNotEditable
	}
	obj["rules"], _ = json.Marshal(rules)
	updated, err := json.Marshal(obj)
	if err != nil {
		return "", "", errNotEditable
	}
	return string(updated), previous, nil
}

// Reject ambiguous keys before converting to maps. Sorting such keys can
// otherwise change settings unrelated to the instruction being edited.
func uniqueAuditJSON(dec *json.Decoder) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	seen := make(map[string]bool)
	for dec.More() {
		if delim == '{' {
			k, err := dec.Token()
			if err != nil {
				return false
			}
			key, ok := k.(string)
			if !ok {
				return false
			}
			canonical := strings.ToLower(key)
			if seen[canonical] {
				return false
			}
			seen[canonical] = true
		}
		if !uniqueAuditJSON(dec) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func ApplyRuleInstructions(ctx context.Context, admin model.User, expected, ruleID, next string) (op.AuditSettingSnapshot, error) {
	if !admin.IsAdmin() || !admin.IsActive() || admin.ID <= 0 {
		return op.AuditSettingSnapshot{}, op.ErrAuditIdentityChanged
	}
	snap, err := op.ReadAuditSetting(ctx, model.SettingKeyRequestAudit)
	if err != nil {
		return op.AuditSettingSnapshot{}, err
	}
	if expected != snap.Revision {
		return op.AuditSettingSnapshot{}, op.ErrAuditRevisionConflict
	}
	raw, previous, err := replaceInstruction(snap.Value, ruleID, next)
	if err != nil {
		return op.AuditSettingSnapshot{}, &Invalid{Cause: err}
	}
	return commitAudit(ctx, model.Setting{Key: model.SettingKeyRequestAudit, Value: raw}, expected, model.AuditSettingChange{AdminID: admin.ID, Source: "assistant", RuleID: ruleID, PreviousInstructions: previous}, &admin)
}
