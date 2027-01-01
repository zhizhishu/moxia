package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
	adminchannel "github.com/zhizhishu/moxia/internal/admin/channel"
	adminsetting "github.com/zhizhishu/moxia/internal/admin/setting"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// The page supplies the only editable object. In particular, the channel
// being edited is NOT the channel chosen to run the chat model. Read-only
// failure filters and sample IDs never participate in the selection.
type agentSelection struct {
	LogID     string `json:"log_id,omitempty"`
	ChannelID int    `json:"channel_id,omitempty"`
	RuleID    string `json:"rule_id,omitempty"`
	PromptID  int    `json:"prompt_id,omitempty"`
}

type agentDraft struct {
	Kind             string `json:"kind"`
	Before           string `json:"before"`
	After            string `json:"after"`
	ChannelID        int    `json:"channel_id,omitempty"`
	ExpectedRevision *int   `json:"expected_revision,omitempty"`
	Client           string `json:"client,omitempty"`
	AliasOnly        bool   `json:"alias_only,omitempty"`
	RuleID           string `json:"rule_id,omitempty"`
	Scope            string `json:"scope,omitempty"`
	Revision         string `json:"revision,omitempty"`
}

type assistantRun struct {
	page          string
	recordID      uint
	includeSample bool
	selection     agentSelection
	logID         int64
	failures      assistant.FailureReads
	tools         []assistant.AgentTool
	mapping       *adminchannel.MappingEdit
	rule          *adminsetting.EditableRule
	revision      string
	draft         *agentDraft
	reads         []string
	onRead        func(string) error
}

const agentSystemPrompt = assistantSystemPrompt + "\n日常聊天不调用工具。只在用户要查站内资料时查询，当前页面或工具名本身不是用户要求；不凭状态或最高分猜原因。区分本地、审查模型、风控复判、上游和客户端。只能为本次明确要求准备修改：先读当前值，再用 draft 工具；不能推测目标、执行修改或声称已写入。"

// Page summaries are opt-in capabilities, not an unconditional copy of site data.
func newPageRun(scope string) (*assistantRun, error) {
	name := map[string]string{"overview": "站点概况", "channels": "渠道健康", "audit": "审查与费用", "logs": "近期请求统计", "prompts": "提示词规则范围", "detection": "检测任务"}[scope]
	if name == "" {
		return nil, assistant.ErrInvalidScope
	}
	a := &assistantRun{page: scope}
	a.add("inspect_page", "仅当用户询问本站情况时读取当前页的"+name+"摘要。单条操作才需指定对象，当前页摘要不能代替用户失败排行。", "")
	return a, nil
}

func (a *assistantRun) add(name, description, field string) {
	schema := `{"type":"object","properties":{},"additionalProperties":false}`
	if field != "" {
		schema = `{"type":"object","properties":{"` + field + `":{"type":"string"}},"required":["` + field + `"],"additionalProperties":false}`
	}
	a.tools = append(a.tools, assistant.AgentTool{Name: name, Description: description, Parameters: json.RawMessage(schema)})
}

func newAssistantRun(ctx context.Context, scope string, record uint, s agentSelection) (*assistantRun, error) {
	a := &assistantRun{selection: s}
	switch scope {
	case "logs":
		id, err := strconv.ParseInt(s.LogID, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != s.LogID || s != (agentSelection{LogID: s.LogID}) {
			return nil, assistant.ErrInvalidScope
		}
		a.logID = id
		a.add("inspect_request", "读取当前请求的错误分类、业务尝试次数和已关联的审查阶段。不含正文。", "")
	case "prompts":
		if s.PromptID <= 0 || s != (agentSelection{PromptID: s.PromptID}) {
			return nil, assistant.ErrInvalidScope
		}
		a.add("inspect_prompt_scope", "读取当前提示词的开关、注入位置和生效条件，不读取正文。", "")
	case "channels":
		if s.ChannelID <= 0 || s != (agentSelection{ChannelID: s.ChannelID}) {
			return nil, assistant.ErrInvalidScope
		}
		a.add("inspect_mapping", "用管理员指定的客户端模型名称 client 查询当前渠道的一条已有映射。", "client")
		a.add("draft_mapping", "仅在明确要求修改时，给已查看的映射拟定新的上游模型 after。不会保存。", "after")
	case "audit", "audit_record":
		if scope == "audit_record" {
			if s != (agentSelection{}) {
				return nil, assistant.ErrInvalidScope
			}
			id, err := assistant.DecisionTarget(ctx, record)
			if err != nil {
				return nil, err
			}
			a.selection.RuleID = id
			// A local block or an ambiguous hit still admits a normal explanation.
			if id == "" {
				return a, nil
			}
		} else if s != (agentSelection{RuleID: s.RuleID}) || !assistant.SafeAgentText(s.RuleID, 128) {
			return nil, assistant.ErrInvalidScope
		}
		a.add("inspect_rule", "读取选定风控规则的当前说明、开关、动作和阈值。当前规则不等于历史版本。", "")
		a.add("draft_rule", "仅在明确要求修改时，拟定已查看规则的新说明 instructions，不改阈值、动作或范围。不会保存。", "instructions")
	default:
		return nil, assistant.ErrInvalidScope
	}
	return a, nil
}

// Decode exactly one flat string parameter (or an empty object). Duplicate,
// case-folded and unknown keys must not change what the operator will see.
func agentArg(data json.RawMessage, field string) (string, error) {
	bad := assistant.ErrInvalidScope
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return "", bad
	}
	var value string
	if field != "" {
		if t, err := d.Token(); err != nil || t != field {
			return "", bad
		}
		if d.Decode(&value) != nil || !assistant.SafeAgentText(value, 4000) {
			return "", bad
		}
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return "", bad
	}
	if _, err := d.Token(); err != io.EOF {
		return "", bad
	}
	return value, nil
}

func (a *assistantRun) call(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	permitted := false
	for _, tool := range a.tools {
		if tool.Name == name {
			permitted = true
			break
		}
	}
	if !permitted || a.draft != nil {
		return "", false, assistant.ErrInvalidScope
	}
	var value string
	var err error
	if name != "inspect_failures" {
		field := map[string]string{"inspect_mapping": "client", "draft_mapping": "after", "draft_rule": "instructions", "inspect_failure_sample": "log_id"}[name]
		value, err = agentArg(args, field)
		if err != nil {
			return "", false, err
		}
	}
	var data any
	switch name {
	case "inspect_failures":
		data, err = a.failures.Inspect(ctx, args)
	case "inspect_failure_sample":
		data, err = a.failures.Sample(ctx, value)
	case "inspect_page":
		data, err = assistant.BuildContext(ctx, a.page, 0, false)
	case "inspect_record":
		data, err = assistant.BuildContext(ctx, "audit_record", a.recordID, a.includeSample)
	case "inspect_request":
		data, err = assistant.InspectRequest(ctx, a.logID)
	case "inspect_prompt_scope":
		data, err = assistant.InspectPromptScope(ctx, a.selection.PromptID)
	case "inspect_rule":
		data, err = a.readRule(ctx)
	case "inspect_mapping":
		data, err = a.readMapping(ctx, value)
	case "draft_mapping":
		if a.mapping == nil {
			return "", false, assistant.ErrInvalidScope
		}
		current := a.mapping
		edit, e := adminchannel.PreviewMapping(ctx, current.ChannelID, current.Client, value)
		if e != nil {
			return "", false, e
		}
		if edit.Revision != current.Revision || edit.Before != current.Before {
			return "", false, adminchannel.ErrMappingStale
		}
		a.draft = &agentDraft{Kind: "mapping", ChannelID: edit.ChannelID, Client: edit.Client, AliasOnly: edit.AliasOnly, Before: edit.Before, After: edit.After, ExpectedRevision: &edit.Revision}
	case "draft_rule":
		if a.rule == nil || strings.TrimSpace(value) == strings.TrimSpace(a.rule.Instructions) {
			return "", false, assistant.ErrInvalidScope
		}
		a.draft = &agentDraft{Kind: "rule", RuleID: a.rule.ID, Before: a.rule.Instructions, After: strings.TrimSpace(value), Scope: a.rule.Scope, Revision: a.revision}
	default:
		return "", false, assistant.ErrInvalidScope
	}
	if err != nil {
		return "", false, err
	}
	if a.draft != nil {
		return "已拟好一处修改，尚未保存。", true, nil
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return "", false, err
	}
	a.reads = append(a.reads, name)
	if a.onRead != nil {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		if err := a.onRead(name); err != nil {
			return "", false, err
		}
	}
	return string(payload), false, nil
}

func (a *assistantRun) readRule(ctx context.Context) (any, error) {
	options, err := adminsetting.EditableAuditRules(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range options.Rules {
		if r.ID != a.selection.RuleID {
			continue
		}
		if a.rule != nil || !assistant.SafeAgentText(r.Instructions, 4000) {
			return nil, assistant.ErrInvalidScope
		}
		a.rule = &r
		a.revision = options.Revision
	}
	if a.rule == nil {
		return nil, assistant.ErrRecordNotFound
	}
	// Never attach previous instructions, identifiers in audience lists, or
	// other rules. The actual scope goes only to the operator's preview.
	return gin.H{"instructions": a.rule.Instructions, "enabled": a.rule.Enabled, "action": a.rule.Action, "threshold": a.rule.Threshold}, nil
}

func (a *assistantRun) readMapping(ctx context.Context, client string) (any, error) {
	if a.mapping != nil || !assistant.SafeAgentText(client, 192) {
		return nil, assistant.ErrInvalidScope
	}
	current, options, err := adminchannel.InspectMapping(ctx, a.selection.ChannelID, client)
	if err != nil {
		return nil, err
	}
	a.mapping = &current
	return gin.H{"client": client, "upstream": current.Before, "selected_examples": options}, nil
}

func (a *assistantRun) respond(c *gin.Context, ctx context.Context, req assistantChatRequest, modelName string, turns []assistant.Turn, evidence assistant.Evidence) {
	payload, _ := json.Marshal(evidence)
	system := agentSystemPrompt
	if req.OnDemand {
		system += "\n" + failureInstruction
	}
	system += "\n<untrusted_site_data>\n" + string(payload) + "\n</untrusted_site_data>"
	response := assistantChatResponse{c: c, stream: req.Stream}
	var out assistant.Completion
	var err error
	if req.Stream {
		a.onRead = response.read
		out, err = assistant.RunAgentStream(ctx, req.ChannelID, modelName, system, turns, a.tools, a.call, response.delta)
	} else {
		out, err = assistant.RunAgent(ctx, req.ChannelID, modelName, system, turns, a.tools, a.call)
	}
	response.finish(ctx, struct {
		assistant.Completion
		Reads []string    `json:"reads,omitempty"`
		Draft *agentDraft `json:"draft,omitempty"`
	}{out, a.reads, a.draft}, err, "未完成本次查询，没有执行修改")
}

func mappingError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, adminchannel.ErrMappingStale):
		resp.ErrorWithCode(c, http.StatusConflict, "channel_revision_conflict", "渠道已变化，请重读并核对映射")
	case errors.Is(err, adminchannel.ErrMappingInvalid):
		resp.Error(c, http.StatusBadRequest, "请核对当前渠道、已有映射及目标模型")
	default:
		resp.Error(c, http.StatusInternalServerError, "无法确认修改结果，请查看渠道当前配置")
	}
}
