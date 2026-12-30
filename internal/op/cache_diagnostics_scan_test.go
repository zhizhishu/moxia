package op

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Only the Plan B byte-for-byte export fixture needs materialized inputs.
func cacheDiagnosticLogs(ctx context.Context) ([]model.RelayLog, error) {
	var rows []model.RelayLog
	err := walkCacheDiagnosticLogs(ctx, func(row model.RelayLog) {
		rows = append(rows, row)
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func observeCacheDiagnosticQueries(t *testing.T, ctx context.Context, observe func(*gorm.DB)) {
	t.Helper()
	const name = "test:cache_diagnostic_queries"
	queries := db.GetReadDB().Callback().Query()
	if err := queries.After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Context == ctx {
			observe(tx)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := queries.Remove(name); err != nil {
			t.Error(err)
		}
	})
}

func TestCacheDiagnosticsAcrossPages(t *testing.T) {
	ctx, cancel := context.WithCancel(setupRelayLogTest(t))
	defer cancel()
	const page = cacheDiagnosticPageSize
	const valid = 2*page + 1
	// Same stable user anchor as the 6303/6304 fixture, but one key is only
	// on the oldest page. An entire intermediate page is local validation.
	body := `{"model":"requested","prompt_cache_key":"key-a","input":"` + strings.Repeat("x", RelayLogBodyChunkThreshold) + `"}`
	rows := make([]model.RelayLog, 3*page+1)
	for i := range rows {
		rows[i] = model.RelayLog{
			ID: int64(10000 + 7*i), Time: 1700000000, UserID: 23, APIKeyID: 42,
			RequestEndpoint: "responses", RequestPath: "/v1/responses",
			RequestModelName: "requested", ActualModelName: "routed", RequestContent: body,
			InputTokens: 120, CacheInputTokens: 100, CacheHitTokens: 10, CacheWriteTokens: 5,
		}
		if i > page && i <= 2*page {
			rows[i].ErrorStrategy = model.RelayLogErrorStrategyLocalValidation
		}
	}
	rows[0].Time = 1
	rows[0].RequestContent = strings.Replace(body, "key-a", "key-b", 1)
	stored := relayBodyTestSave(t, ctx, rows)
	if !relayBodyCandidate(stored[0].RequestContent) || !relayBodyCandidate(stored[len(stored)-1].RequestContent) {
		t.Fatal("expected chunked requests on both ends of the scan")
	}

	pending := model.RelayLog{
		ID: 9000, Time: 1700000000, APIKeyID: 17, ActualModelName: "actual-only", RequestPath: "/v1/messages",
		InputTokens: 4, CacheHitTokens: 3, CacheWriteTokens: 5,
		RequestContent: `{"system":"` + strings.Repeat("z", cacheDiagnosticAnthropicLongChars) + `"}`,
	}
	relayLogCacheLock.Lock()
	relayLogCache.add(
		model.RelayLog{ID: rows[0].ID, RequestModelName: "stale"},
		model.RelayLog{ID: rows[2*page].ID, RequestModelName: "shadowed-by-local"},
		pending, model.RelayLog{ID: pending.ID, RequestModelName: "duplicate"},
		model.RelayLog{ID: 9001, ErrorCode: model.RelayLogErrorCodeClientEmptyRequest},
	)
	relayLogCacheLock.Unlock()
	t.Cleanup(func() {
		relayLogCacheLock.Lock()
		relayLogCache = relayPendingRing{}
		relayLogCacheLock.Unlock()
	})

	var pages []int64
	var refs, chunks int
	observeCacheDiagnosticQueries(t, ctx, func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "relay_logs":
			pages = append(pages, tx.RowsAffected)
		case "relay_log_body_refs":
			refs++
		case "relay_log_body_chunks":
			chunks++
		}
	})
	got, err := CacheDiagnosticsGet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pages, []int64{page, page, page, 1}) || refs != 3 || chunks != 3 {
		t.Fatalf("expected bounded reads and one hydration per eligible page: pages=%v refs=%d chunks=%d", pages, refs, chunks)
	}
	s := got.Summary
	if s.RequestCount != valid+1 || s.CacheableRequestCount != valid+1 || s.PromptCacheKeyRequestCount != valid ||
		s.MissingPromptCacheKeyRequestCount != 0 || s.AnthropicCacheControlCandidates != 1 ||
		s.CacheHitToken != valid*10+3 || s.CacheWriteToken != valid*5+5 || s.CacheInputToken != valid*100+8 ||
		s.LowCacheRateBucketCount != 3 || s.UnstableCacheKeyBucketCount != 1 {
		t.Fatalf("unexpected multi-page summary: %+v", s)
	}
	if len(got.ByModel) != 2 || len(got.ByUser) != 2 || len(got.ByEndpoint) != 2 {
		t.Fatalf("duplicate or misattributed buckets: %+v", got)
	}
	for _, bucket := range []model.CacheDiagnosticBucket{
		findCacheDiagnosticBucket(t, got.ByUser, "user:23"),
		findCacheDiagnosticBucket(t, got.ByModel, "requested"),
		findCacheDiagnosticBucket(t, got.ByEndpoint, "responses"),
	} {
		if bucket.RequestCount != valid || bucket.DistinctStableAnchors != 1 || bucket.DistinctPromptCacheKeys != 2 || bucket.CacheHitRate != 0.1 {
			t.Fatalf("cross-page key/anchor or cache base mismatch: %+v", bucket)
		}
	}
	for _, bucket := range []model.CacheDiagnosticBucket{
		findCacheDiagnosticBucket(t, got.ByUser, "api_key:17"),
		findCacheDiagnosticBucket(t, got.ByModel, "actual-only"),
		findCacheDiagnosticBucket(t, got.ByEndpoint, "/v1/messages"),
	} {
		if bucket.RequestCount != 1 || bucket.CacheInputToken != 8 || bucket.AnthropicCacheControlCandidates != 1 {
			t.Fatalf("pending attribution mismatch: %+v", bucket)
		}
	}
	for _, issue := range got.Issues {
		if issue.Code == "unstable_prompt_cache_key" && (issue.Scope != "user" || issue.Key != "user:23" || issue.AffectedCount != 2) {
			t.Fatalf("unexpected unstable key scope/count: %+v", issue)
		}
	}
}

func TestCacheDiagnosticsFlushDuringScan(t *testing.T) {
	ctx := setupRelayLogTest(t)
	rows := make([]model.RelayLog, cacheDiagnosticPageSize)
	for i := range rows {
		rows[i] = model.RelayLog{ID: int64(1000 + i), Time: 10}
	}
	relayBodyTestSave(t, ctx, rows)
	// One pending ID will be covered by the next DB page; the other sorts
	// above the scan cursor. Both must survive a mid-scan flush exactly once.
	pending := []model.RelayLog{{ID: 1, Time: 10}, {ID: 100000, Time: 10}}
	relayLogCacheLock.Lock()
	relayLogCache.add(pending...)
	through := relayLogCache.seq
	relayLogCacheLock.Unlock()
	counts := map[int64]int{}
	err := walkCacheDiagnosticLogs(ctx, func(row model.RelayLog) {
		counts[row.ID]++
		if len(counts) == 1 {
			relayBodyTestSave(t, ctx, pending)
			relayLogCacheLock.Lock()
			relayLogCache.finish(through)
			relayLogCacheLock.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != len(rows)+len(pending) || counts[1] != 1 || counts[100000] != 1 {
		t.Fatalf("lost or double-counted rows across flush: %v", counts)
	}
}

func TestCacheDiagnosticsCancelAndReadFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(setupRelayLogTest(t))
	defer cancel()
	rows := make([]model.RelayLog, cacheDiagnosticPageSize+1)
	for i := range rows {
		rows[i] = model.RelayLog{ID: int64(i + 1), Time: 10, RequestContent: `{}`}
	}
	rows[0].RequestContent = `{"input":"` + strings.Repeat("a", RelayLogBodyChunkThreshold) + `"}`
	relayBodyTestSave(t, ctx, rows)

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	visited := 0
	err := walkCacheDiagnosticLogs(stopped, func(model.RelayLog) {
		visited++
		stop()
	})
	if !errors.Is(err, context.Canceled) || visited != 1 {
		t.Fatalf("canceled scan visited %d rows: %v", visited, err)
	}
	if got, err := CacheDiagnosticsGet(stopped); !errors.Is(err, context.Canceled) || got.Summary.RequestCount != 0 {
		t.Fatalf("pre-canceled diagnostics: %+v, %v", got.Summary, err)
	}

	failure := errors.New("synthetic read failure")
	var target string
	var pages int
	observeCacheDiagnosticQueries(t, ctx, func(tx *gorm.DB) {
		if tx.Statement.Table == "relay_logs" {
			pages++
		}
		if pages == 2 && tx.Statement.Table == target {
			tx.AddError(failure)
		}
	})
	for _, table := range []string{"relay_logs", "relay_log_body_refs", "relay_log_body_chunks"} {
		target, pages = table, 0
		got, err := CacheDiagnosticsGet(ctx)
		if !errors.Is(err, failure) || !reflect.DeepEqual(got, model.CacheDiagnostics{}) {
			t.Fatalf("%s read exposed partial diagnostics: %+v, %v", table, got, err)
		}
	}
}
