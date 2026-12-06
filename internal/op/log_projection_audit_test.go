package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 投影：出站缓存断点摘要只在管理员详情（RelayLogGetByID）里可见。
//
// 两个不动点：列表/实时流（OmitContent）逐条清掉但**不原地改共享切片**；非管理员
// （Redact）整条 attempts 都不下发，因此挂在 attempt 上的摘要零泄漏。

func cacheSummaryAttemptsFixture() []model.ChannelAttempt {
	return []model.ChannelAttempt{
		{
			ChannelID:   7,
			ChannelName: "ch-7",
			AttemptNum:  1,
			Status:      model.AttemptSuccess,
			CacheSummary: &model.OutboundCacheSummary{
				Status:    model.OutboundCacheSummaryStatusOK,
				Total:     1,
				BodyBytes: 2048,
				Slots: []model.OutboundCacheSlot{{
					Path:      "messages[3].content[1]",
					BlockType: "tool_result",
					CacheType: "ephemeral",
				}},
			},
		},
	}
}

func TestRelayLogOmitContentClearsCacheSummaryOnACopy(t *testing.T) {
	shared := cacheSummaryAttemptsFixture()
	original := shared[0].CacheSummary
	row := model.RelayLog{ID: 42, RequestContent: "body", Attempts: shared}

	omitted := RelayLogOmitContent(row)

	if len(omitted.Attempts) != len(shared) {
		t.Fatalf("attempts dropped from the list payload: %d", len(omitted.Attempts))
	}
	for i := range omitted.Attempts {
		if omitted.Attempts[i].CacheSummary != nil {
			t.Fatalf("list payload must not carry cache_summary, attempt %d has one", i)
		}
	}
	// 🔴 共享切片必须原封不动：原地清就是拿读路径的副作用去污染缓存/调用方的对象。
	if shared[0].CacheSummary != original {
		t.Fatal("RelayLogOmitContent mutated the shared attempts slice in place")
	}
	// 新切片是副本，不是同一个底层数组。
	omitted.Attempts[0].ChannelName = "changed"
	if shared[0].ChannelName != "ch-7" {
		t.Fatal("omitted attempts must be a copy, not an alias")
	}
	// 其余 attempt 字段仍照旧下发（只清摘要这一项）。
	if omitted.Attempts[0].ChannelID != 7 || omitted.Attempts[0].Status != model.AttemptSuccess {
		t.Fatalf("unrelated attempt fields changed: %#v", omitted.Attempts[0])
	}
}

func TestRelayLogOmitContentLeavesCacheSummaryLessRowsUntouched(t *testing.T) {
	shared := []model.ChannelAttempt{{ChannelID: 3, AttemptNum: 1, Status: model.AttemptSuccess}}
	omitted := RelayLogOmitContent(model.RelayLog{ID: 7, Attempts: shared})
	if len(omitted.Attempts) != 1 || omitted.Attempts[0].ChannelID != 3 {
		t.Fatalf("attempts must pass through when no summary is attached: %#v", omitted.Attempts)
	}
}

// 普通用户（Redact）连 attempts 都看不到，摘要自然无处泄漏。
func TestRelayLogRedactDropsAttemptsSoCacheSummaryNeverLeaks(t *testing.T) {
	row := model.RelayLog{
		ID:                  9,
		RequestContent:      `{"messages":[{"content":"secret"}]}`,
		UpstreamRequestBody: `{"messages":[{"content":"secret"}]}`,
		Attempts:            cacheSummaryAttemptsFixture(),
	}
	redacted := RelayLogRedact(row)
	if len(redacted.Attempts) != 0 {
		t.Fatalf("redacted row must not expose attempts, got %#v", redacted.Attempts)
	}
	if redacted.RequestContent != "" || redacted.UpstreamRequestBody != "" {
		t.Fatal("redaction must still clear the bodies")
	}
	if row.Attempts[0].CacheSummary == nil {
		t.Fatal("redaction must not mutate the caller's row")
	}
}
