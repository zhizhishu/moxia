package op

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 队列位置只认全库一条队：worker 取的是全库最早的一行 pending（ModelAuditCreativeClaimNext
// 按 id 升序），所以一张图排第几 = 它 id 前面还有几行 running/pending + 1，跟轮次无关。
func TestCreativeQueuePositionsAreGlobalFIFO(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	// 入队顺序就是 id 顺序，中间特意夹一张已经出完的（终态不排队，不能把后面的位置顶大）
	// 和一张在出的（running 要算进去）。
	firstInRoundA := seedCreativeInRound(t, "r-a", model.CreativePending, false, now)
	doneInRoundA := seedCreativeInRound(t, "r-a", model.CreativeDone, false, now)
	pendingInRoundB := seedCreativeInRound(t, "r-b", model.CreativePending, false, now)
	runningInRoundC := seedCreativeInRound(t, "r-c", model.CreativeRunning, false, now)
	lastInRoundA := seedCreativeInRound(t, "r-a", model.CreativePending, false, now)

	for _, c := range []struct {
		round string
		want  map[int64]int
	}{
		// r-a 的第三张排在 4：前面有 r-b 那张 pending 和 r-c 那张 running。
		{"r-a", map[int64]int{firstInRoundA: 1, doneInRoundA: 0, lastInRoundA: 4}},
		{"r-b", map[int64]int{pendingInRoundB: 2}},
		{"r-c", map[int64]int{runningInRoundC: 0}},
	} {
		items, err := ModelAuditCreativeList(ctx, c.round)
		if err != nil {
			t.Fatalf("list %s: %v", c.round, err)
		}
		if len(items) != len(c.want) {
			t.Fatalf("round %s listed %d rows, want %d", c.round, len(items), len(c.want))
		}
		for _, item := range items {
			want, ok := c.want[item.ID]
			if !ok {
				t.Fatalf("round %s listed an unexpected row %d", c.round, item.ID)
			}
			if item.QueuePosition != want {
				t.Fatalf("round %s row %d queue_position = %d, want %d", c.round, item.ID, item.QueuePosition, want)
			}
		}
	}

	// 位置是读出来的、不落库：重新读这一行还是 0（gorm:"-" 不建列，所以不需要迁移）。
	var stored model.ModelAuditCreative
	if err := db.GetDB().Where("id = ?", firstInRoundA).First(&stored).Error; err != nil {
		t.Fatalf("reload row: %v", err)
	}
	if stored.QueuePosition != 0 {
		t.Fatalf("queue position must not be persisted, got %d", stored.QueuePosition)
	}
}

// 一张在出的都没有时：第一个 pending 就是 1（「即将开始…」），第二张 pending 是 2。
func TestCreativeQueuePositionFirstPendingIsNext(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	finished := seedCreativeInRound(t, "r-1", model.CreativeRunning, false, now)
	first := seedCreativeInRound(t, "r-2", model.CreativePending, false, now)
	second := seedCreativeInRound(t, "r-3", model.CreativePending, false, now)

	// 先把唯一那张 running 出完：队里只剩 pending。
	if err := ModelAuditCreativeFinish(ctx, finished, CreativeOutcome{Status: model.CreativeDone}, now); err != nil {
		t.Fatalf("finish running row: %v", err)
	}
	for _, c := range []struct {
		round string
		id    int64
		want  int
	}{
		{"r-2", first, 1},
		{"r-3", second, 2},
	} {
		items, err := ModelAuditCreativeList(ctx, c.round)
		if err != nil || len(items) != 1 {
			t.Fatalf("list %s = %d rows, %v", c.round, len(items), err)
		}
		if items[0].QueuePosition != c.want {
			t.Fatalf("row %d queue_position = %d, want %d", c.id, items[0].QueuePosition, c.want)
		}
	}

	// 再让 first 开跑：第二张 pending 前面就有 1 张 running，位置变成 2。
	if err := db.GetDB().Model(&model.ModelAuditCreative{}).
		Where("id = ?", first).Update("status", model.CreativeRunning).Error; err != nil {
		t.Fatalf("mark first running: %v", err)
	}
	items, err := ModelAuditCreativeList(ctx, "r-3")
	if err != nil || len(items) != 1 || items[0].QueuePosition != 2 {
		t.Fatalf("after one starts, pending position = %+v, %v; want 2", items, err)
	}
}

// 一轮只多一条队位查询：列表 1 条 + 队位 1 条 = 2；按图逐张查（1+N）会在这里红。
// 没有 pending 的轮次连那一条都不发。
func TestCreativeListQueuePositionQueryCount(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	for i := 0; i < 3; i++ {
		seedCreativeInRound(t, "r-many", model.CreativePending, false, now)
	}
	seedCreativeInRound(t, "r-settled", model.CreativeDone, false, now)

	queries := countCreativeQueries(t)
	if items, err := ModelAuditCreativeList(ctx, "r-many"); err != nil || len(items) != 3 {
		t.Fatalf("list pending round = %d rows, %v", len(items), err)
	}
	if got := *queries; got != 2 {
		t.Fatalf("listing a round with 3 pending rows ran %d queries, want 2 (list + one queue query)", got)
	}

	*queries = 0
	if items, err := ModelAuditCreativeList(ctx, "r-settled"); err != nil || len(items) != 1 {
		t.Fatalf("list settled round = %d rows, %v", len(items), err)
	}
	if got := *queries; got != 1 {
		t.Fatalf("listing a round without pending rows ran %d queries, want 1 (the queue query must be skipped)", got)
	}
}

// 只对 pending 赋值：running/终态行的 JSON 里连这个键都不该有（前端缺字段就走回退文案）。
func TestCreativeQueuePositionJSONOnlyForPending(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	pending := seedCreativeInRound(t, "r-json", model.CreativePending, false, now)
	running := seedCreativeInRound(t, "r-json", model.CreativeRunning, false, now)

	items, err := ModelAuditCreativeList(ctx, "r-json")
	if err != nil || len(items) != 2 {
		t.Fatalf("list = %d rows, %v", len(items), err)
	}
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal row %d: %v", item.ID, err)
		}
		has := strings.Contains(string(data), `"queue_position":`)
		switch item.ID {
		case pending:
			if !has || !strings.Contains(string(data), `"queue_position":1`) {
				t.Fatalf("pending row must carry queue_position 1, got %s", data)
			}
		case running:
			if has {
				t.Fatalf("running row must not carry queue_position, got %s", data)
			}
		default:
			t.Fatalf("unexpected row %d", item.ID)
		}
	}
}

// countCreativeQueries 数打在 model_audit_creatives 上的 SELECT（gorm query 回调），
// 注册方式与 setting_write_lock_test.go 一致，用完在 cleanup 里摘掉。
func countCreativeQueries(t *testing.T) *int {
	t.Helper()
	count := 0
	const name = "test:count_creative_queries"
	if err := db.GetDB().Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "model_audit_creatives" {
			count++
		}
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	t.Cleanup(func() { _ = db.GetDB().Callback().Query().Remove(name) })
	return &count
}
