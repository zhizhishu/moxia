package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/zhizhishu/moxia/internal/op"
)

// FailureReads belongs to one invocation of RunAgent. Never populate it from
// selected objects, earlier chat, memory or IDs supplied by the model.
type FailureReads struct {
	samples map[string]struct{}
}

// Reuse the agent's duplicate-aware decoder, including for escaped keys. No
// null/empty defaults: a bad user filter must never turn into a site-wide read.
func failureArgs(raw json.RawMessage) (op.AssistantFailureQuery, error) {
	var q op.AssistantFailureQuery
	if len(raw) > 512 {
		return q, ErrInvalidScope
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	v, ok := agentJSONValue(decoder, 0)
	obj, object := v.(map[string]any)
	if _, err := decoder.Token(); !ok || !object || err != io.EOF {
		return q, ErrInvalidScope
	}
	for key, value := range obj {
		switch key {
		case "period":
			q.Period, _ = value.(string)
			switch q.Period {
			case "today", "yesterday", "last_24h":
			default:
				return q, ErrInvalidScope
			}
		case "from", "to":
			date, _ := value.(string)
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				return q, ErrInvalidScope
			}
			if key == "from" {
				q.From = date
			} else {
				q.To = date
			}
		case "user_id":
			number, numeric := value.(json.Number)
			id, err := strconv.Atoi(number.String())
			if !numeric || err != nil || id <= 0 {
				return q, ErrInvalidScope
			}
			q.UserID = id
		default:
			return q, ErrInvalidScope
		}
	}
	if q.Period == "" {
		if q.From == "" || q.To == "" || q.To < q.From {
			return q, ErrInvalidScope
		}
	} else if q.From != "" || q.To != "" {
		return q, ErrInvalidScope
	}
	return q, nil
}

func (f *FailureReads) Inspect(ctx context.Context, args json.RawMessage) (op.AssistantFailureReport, error) {
	q, err := failureArgs(args)
	if err != nil {
		return op.AssistantFailureReport{}, err
	}
	if err := evidenceCheckStore("失败统计"); err != nil {
		return op.AssistantFailureReport{}, err
	}
	report, err := op.AssistantFailures(ctx, q)
	var rangeErr *op.StatsRangeError
	if errors.As(err, &rangeErr) {
		return op.AssistantFailureReport{}, ErrInvalidScope
	}
	if err != nil {
		return op.AssistantFailureReport{}, evidenceWrapReadError("失败统计", err)
	}
	if f.samples == nil {
		f.samples = make(map[string]struct{})
	}
	allow := func(u *op.AssistantFailureUser) {
		if u != nil && u.Sample != nil {
			f.samples[u.Sample.LogID] = struct{}{}
		}
	}
	for i := range report.Users {
		allow(&report.Users[i])
	}
	allow(report.Unassigned)
	return report, nil
}

// Sample can enrich only a representative just shown in this run. The existing
// request inspector projects metadata and bounded audit stages, never bodies.
func (f *FailureReads) Sample(ctx context.Context, logID string) (Evidence, error) {
	if _, shown := f.samples[logID]; !shown {
		return Evidence{}, ErrInvalidScope
	}
	id, err := strconv.ParseInt(logID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != logID {
		return Evidence{}, ErrInvalidScope
	}
	ev, err := InspectRequest(ctx, id)
	if errors.Is(err, ErrRecordNotFound) {
		return Evidence{Title: "失败样本 #" + logID, Lines: []string{"当前无落库明细，可能待写入或已清理。只引用本轮统计中的样本信息。"}}, nil
	}
	return ev, err
}
