package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"gorm.io/gorm"
)

// Walk exactly one object. Never let "last key wins" change the user's
// billable intent (including when a duplicate kind selects the legacy path).
func walkAuditObject(raw []byte, visit func(string, json.RawMessage) error) error {
	bad := errors.New("需要单个有效 JSON 对象，不能包含重复字段")
	if !utf8.Valid(raw) {
		return bad
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return bad
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[strings.ToLower(name)] {
			return bad
		}
		seen[strings.ToLower(name)] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return bad
		}
		if err := visit(name, value); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return bad
	}
	if _, err := dec.Token(); err != io.EOF {
		return bad
	}
	return nil
}

func peekAuditEnqueueKind(raw []byte) (string, error) {
	var kind string
	var hasDrift bool
	err := walkAuditObject(raw, func(name string, value json.RawMessage) error {
		switch {
		case strings.EqualFold(name, "kind"):
			if err := json.Unmarshal(value, &kind); err != nil {
				return errors.New("kind 必须是字符串")
			}
		case strings.EqualFold(name, "drift"):
			hasDrift = true
		}
		return nil
	})
	kind = strings.TrimSpace(kind)
	if err == nil && hasDrift && kind != model.AuditKindDrift {
		err = errors.New("drift 参数需要 kind=drift_check")
	}
	return kind, err
}

// Every field must be explicitly present and non-null except optionalKey.
// Checking literal names also rejects Go's default case-insensitive aliases.
func bindDriftFields(raw []byte, fields map[string]any, optionalKey string) error {
	if err := walkAuditObject(raw, func(key string, value json.RawMessage) error {
		dst, ok := fields[key]
		if !ok {
			return errors.New("漂移复测不接受该字段")
		}
		if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, dst) != nil {
			return errors.New("漂移复测参数类型不正确")
		}
		delete(fields, key)
		return nil
	}); err != nil {
		return err
	}
	delete(fields, optionalKey)
	if len(fields) != 0 {
		return errors.New("缺少漂移复测必填字段")
	}
	return nil
}

func driftOpError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, op.ErrAuditAlreadyQueued):
		status = http.StatusConflict
	case errors.Is(err, gorm.ErrRecordNotFound):
		status = http.StatusNotFound
	}
	resp.Error(c, status, err.Error())
}

func enqueueDriftAudit(c *gin.Context, raw []byte) {
	var channelID, repeats int
	var kind string
	var models []string
	var options json.RawMessage
	err := bindDriftFields(raw, map[string]any{
		"channel_id": &channelID, "kind": &kind, "models": &models, "drift": &options,
	}, "")
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if kind != model.AuditKindDrift || channelID <= 0 || len(models) != 1 || strings.TrimSpace(models[0]) == "" {
		resp.Error(c, http.StatusBadRequest, "需要 kind=drift_check、正整数 channel_id 和唯一的非空模型名")
		return
	}
	suiteID := drift.SuiteID
	var want bool
	err = bindDriftFields(options, map[string]any{
		"repeats": &repeats, "want_logprobs": &want, "suite_id": &suiteID,
	}, "suite_id")
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if (repeats != 1 && repeats != 2) || suiteID != drift.SuiteID {
		resp.Error(c, http.StatusBadRequest, "repeats 只能是 1 或 2，suite_id 必须匹配当前固定题集")
		return
	}
	out, err := op.ModelAuditEnqueueDrift(c.Request.Context(), channelID, strings.TrimSpace(models[0]), repeats, want, suiteID)
	if err != nil {
		driftOpError(c, err)
		return
	}
	resp.Success(c, out)
}

func getDriftPlan(c *gin.Context) {
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "查询参数格式不正确")
		return
	}
	for k, v := range q {
		if len(v) != 1 || (k != "channel_id" && k != "model" && k != "repeats" && k != "want_logprobs") {
			resp.Error(c, http.StatusBadRequest, "漂移计划包含重复或未知参数")
			return
		}
	}
	channelID, err := strconv.Atoi(q.Get("channel_id"))
	name := strings.TrimSpace(q.Get("model"))
	if err != nil || channelID <= 0 || name == "" {
		resp.Error(c, http.StatusBadRequest, "需要正整数 channel_id 和非空 model")
		return
	}
	repeats := 1
	if q.Has("repeats") {
		switch q.Get("repeats") {
		case "1":
		case "2":
			repeats = 2
		default:
			resp.Error(c, http.StatusBadRequest, "repeats 只能是 1 或 2")
			return
		}
	}
	want := q.Get("want_logprobs") == "true"
	if q.Has("want_logprobs") && !want && q.Get("want_logprobs") != "false" {
		resp.Error(c, http.StatusBadRequest, "want_logprobs 必须是 true 或 false")
		return
	}
	out, err := op.ModelAuditDriftPlan(c.Request.Context(), channelID, name, repeats, want)
	if err != nil {
		driftOpError(c, err)
		return
	}
	resp.Success(c, out)
}

// Offline comparison never uses a channel, sender, queue, or feature flag.
func compareDriftResults(c *gin.Context) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, hlwyRequestBodyLimit))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "请求体不可读或超过上限")
		return
	}
	var candidate, baseline int64
	err = bindDriftFields(body, map[string]any{
		"result_id": &candidate, "baseline_result_id": &baseline,
	}, "")
	if err != nil || candidate <= 0 || baseline <= 0 {
		resp.Error(c, http.StatusBadRequest, "仅接受正整数 result_id 和 baseline_result_id")
		return
	}
	out, err := op.ModelAuditCompareDrift(c.Request.Context(), candidate, baseline)
	if err != nil {
		driftOpError(c, err)
		return
	}
	resp.Success(c, out)
}
