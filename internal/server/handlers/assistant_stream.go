package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/gin-gonic/gin"
	adminchannel "github.com/zhizhishu/moxia/internal/admin/channel"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// Keep the response uncommitted until the first real event. In particular a
// failed channel lookup or a rejected first tool still gets its HTTP error.
type assistantChatResponse struct {
	c       *gin.Context
	stream  bool
	started bool
	failed  error
}

type assistantStreamEvent struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Label   string `json:"label,omitempty"`
	Result  any    `json:"result,omitempty"`
	Message string `json:"message,omitempty"`
}

func (r *assistantChatResponse) emit(event assistantStreamEvent) error {
	if r.failed != nil {
		return r.failed
	}
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if !r.started {
		r.c.Header("Content-Type", "application/x-ndjson")
		r.c.Header("X-Accel-Buffering", "no")
		r.started = true
	}
	line = append(line, '\n')
	n, err := r.c.Writer.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		r.failed = err
		return err
	}
	r.c.Writer.Flush()
	return nil
}

func (r *assistantChatResponse) delta(text string) error {
	return r.emit(assistantStreamEvent{Type: "delta", Text: text})
}

// Labels come only from successfully completed local reads, never model text,
// arguments, tool results or proposed edits. The final reads retain their IDs.
func (r *assistantChatResponse) read(name string) error {
	label := map[string]string{
		"inspect_failures":       "已查询失败统计",
		"inspect_failure_sample": "已查看失败样本",
		"inspect_page":           "已读取当前页摘要",
		"inspect_record":         "已查看审查记录",
		"inspect_request":        "已查看请求详情",
		"inspect_prompt_scope":   "已查看提示词范围",
		"inspect_rule":           "已读取风控规则",
		"inspect_mapping":        "已读取渠道映射",
	}[name]
	if label == "" {
		label = "已完成查询"
	}
	return r.emit(assistantStreamEvent{Type: "read", Label: label})
}

func (r *assistantChatResponse) finish(ctx context.Context, result any, err error, fallback string) {
	if r.stream && err == nil {
		err = ctx.Err()
	}
	if err == nil {
		if r.stream {
			_ = r.emit(assistantStreamEvent{Type: "done", Result: result})
		} else {
			resp.Success(r.c, result)
		}
		return
	}
	if !r.started {
		if errors.Is(err, adminchannel.ErrMappingStale) || errors.Is(err, adminchannel.ErrMappingInvalid) {
			mappingError(r.c, err)
		} else {
			writeAssistantError(r.c, err, fallback)
		}
		return
	}
	message := "回复未完成，请重试"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		message = "请求超时，回复未完成"
	case errors.Is(err, context.Canceled):
		message = "请求已取消"
	case errors.Is(err, adminchannel.ErrMappingStale):
		message = "渠道已变化，请重读并核对映射"
	case errors.Is(err, adminchannel.ErrMappingInvalid):
		message = "请核对当前渠道、已有映射及目标模型"
	}
	_ = r.emit(assistantStreamEvent{Type: "error", Message: message})
}
