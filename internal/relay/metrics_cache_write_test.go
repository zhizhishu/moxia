package relay

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	tm "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestRelayLogReportedCacheWriteOnlyOnWinningAttempt(t *testing.T) {
	var resp tm.InternalLLMResponse
	if err := json.Unmarshal([]byte(`{"usage":{"input_tokens":100,"output_tokens":1,"cache_creation_input_tokens":20,
		"input_tokens_details":{"cached_tokens":30,"cache_write_tokens":20,
		"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":20}}}}`), &resp); err != nil {
		t.Fatal(err)
	}
	attempts := []model.ChannelAttempt{
		{ChannelID: 1, ChannelKeyID: 11, ModelName: "older", Status: model.AttemptSuccess},
		{ChannelID: 1, ChannelKeyID: 12, ModelName: "sample", Status: model.AttemptSuccess},
		{ChannelID: 2, ChannelKeyID: 21, ModelName: "sample", Status: model.AttemptFailed, Msg: model.AttemptMsgRacedOut},
		{ChannelID: 3, ModelName: "skipped", Status: model.AttemptSkipped},
	}
	m := &RelayMetrics{RequestModel: "sample"}
	m.SetInternalResponse(&resp, "sample")
	row := m.buildRelayLog(context.Background(), nil, 0, attempts, 1, "winner")
	if row.CacheHitTokens != 30 || row.CacheWriteTokens != 20 || row.CacheInputTokens != 100 || row.CacheHitRate != 0.3 ||
		row.CacheWrite5mTokens != 0 || row.CacheWrite1hTokens != 0 {
		t.Fatalf("nested evidence changed usage: read=%d write=%d input=%d rate=%v 5m=%d 1h=%d",
			row.CacheHitTokens, row.CacheWriteTokens, row.CacheInputTokens, row.CacheHitRate, row.CacheWrite5mTokens, row.CacheWrite1hTokens)
	}
	if resp.Usage.OpenAICacheWrite == nil || resp.Usage.OpenAICacheWrite.TTL12hTokens == nil {
		t.Fatal("lost upstream breakdown")
	}
	*resp.Usage.OpenAICacheWrite.TTL12hTokens = 999 // The row must own its snapshot.
	raw, err := json.Marshal(row.Attempts)
	if err != nil {
		t.Fatal(err)
	}
	var saved []model.ChannelAttempt
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != len(attempts) {
		t.Fatalf("attempts round trip: %s err=%v", raw, err)
	}
	winner := saved[1]
	if winner.ChannelKeyID != 12 || winner.ModelName != "sample" ||
		winner.ReportedCacheWriteTokens == nil || *winner.ReportedCacheWriteTokens != 20 ||
		winner.ReportedCacheWrite30mTokens == nil || *winner.ReportedCacheWrite30mTokens != 0 ||
		winner.ReportedCacheWrite12hTokens == nil || *winner.ReportedCacheWrite12hTokens != 20 {
		t.Fatalf("lost or misattributed write evidence: %s", raw)
	}
	for i := range saved {
		if i != 1 {
			assertNoReportedCacheWrite(t, saved[i])
		}
		assertNoReportedCacheWrite(t, attempts[i])
	}
	public := op.RelayLogUserSummary(row)
	if public.CacheHitTokens != 30 || public.CacheWriteTokens != 20 || public.CacheInputTokens != 100 || public.CacheHitRate != 0.3 {
		t.Fatalf("unexpected public cache counters: %+v", public)
	}
	for _, projection := range []any{op.RelayLogRedact(row), public} {
		data, err := json.Marshal(projection)
		if err != nil || strings.Contains(string(data), "reported_cache_write") {
			t.Fatalf("attempt evidence leaked to user: %s err=%v", data, err)
		}
	}
}

func TestRelayLogReportedCacheWriteNotEstimatedOrAddedToPrompt(t *testing.T) {
	var usage tm.Usage
	if err := json.Unmarshal([]byte(`{"input_tokens":100,"output_tokens":1,"input_tokens_details":{
		"cached_tokens":20,"cache_write_tokens":70,"cache_write_tokens_details":{"ttl_30m_tokens":30}}}`), &usage); err != nil {
		t.Fatal(err)
	}
	hit, write, input := usageCacheStats(&usage)
	if hit != 20 || input != 100 || cacheHitRate(hit, input) != 0.2 || write != 0 || usage.CacheCreationInputTokensPresent {
		t.Fatalf("nested report changed billed counters: read=%d write=%d input=%d", hit, write, input)
	}
	attempts := []model.ChannelAttempt{{ChannelID: 1, Status: model.AttemptSuccess}}
	resp := &tm.InternalLLMResponse{Usage: &usage}
	winner := attemptsWithReasoningTokenProvenance(attempts, model.RelayLogUsageSourceUpstream, resp)[0]
	if winner.ReportedCacheWriteTokens == nil || *winner.ReportedCacheWriteTokens != 70 ||
		winner.ReportedCacheWrite30mTokens == nil || *winner.ReportedCacheWrite30mTokens != 30 || winner.ReportedCacheWrite12hTokens != nil {
		t.Fatalf("partial report was inferred or discarded: %+v", winner)
	}
	for _, source := range []string{model.RelayLogUsageSourceLocalEstimate, model.RelayLogUsageSourceNoUsage} {
		assertNoReportedCacheWrite(t, attemptsWithReasoningTokenProvenance(attempts, source, resp)[0])
	}
	attempts[0].Status = model.AttemptFailed
	assertNoReportedCacheWrite(t, attemptsWithReasoningTokenProvenance(attempts, model.RelayLogUsageSourceUpstream, resp)[0])
}

func assertNoReportedCacheWrite(t *testing.T, attempt model.ChannelAttempt) {
	t.Helper()
	raw, err := json.Marshal(attempt)
	if err != nil || strings.Contains(string(raw), "reported_cache_write") {
		t.Fatalf("unexpected write report: %s err=%v", raw, err)
	}
}
