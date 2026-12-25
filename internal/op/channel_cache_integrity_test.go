package op

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

type channelQueryGateKey struct{}

type channelQueryGate struct {
	parked  chan struct{}
	release chan struct{}
	once    sync.Once
	skip    int
	seen    int
	mu      sync.Mutex
}

func installChannelQueryGate(t *testing.T, table string, skip int) (*channelQueryGate, context.Context, func()) {
	t.Helper()
	g := &channelQueryGate{parked: make(chan struct{}), release: make(chan struct{}), skip: skip}
	name := nextCallbackName("test:channel_query_gate")
	cb := db.GetDB().Callback().Query().After("gorm:query")
	err := cb.Register(name, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Context == nil {
			return
		}
		gate, _ := tx.Statement.Context.Value(channelQueryGateKey{}).(*channelQueryGate)
		if gate != g || tx.Statement.Table != table {
			return
		}
		g.mu.Lock()
		g.seen++
		n := g.seen
		g.mu.Unlock()
		if n <= g.skip {
			return
		}
		g.once.Do(func() { close(g.parked) })
		<-g.release
	})
	if err != nil {
		t.Fatalf("register query gate: %v", err)
	}
	ctx := context.WithValue(context.Background(), channelQueryGateKey{}, g)
	return g, ctx, func() { _ = cb.Remove(name) }
}

func (g *channelQueryGate) waitParked(t *testing.T) {
	t.Helper()
	select {
	case <-g.parked:
	case <-time.After(5 * time.Second):
		g.open()
		t.Fatal("watchdog: gated query never parked")
	}
}

func (g *channelQueryGate) open() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

func TestDeletedChannelLateRefreshDoesNotResurrectCache(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refresh func(context.Context, int) error
	}{
		{"by_id", func(ctx context.Context, id int) error { return channelRefreshCacheByID(id, ctx) }},
		{"full", func(ctx context.Context, _ int) error { return channelRefreshCache(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupChannelImportTest(t)
			ch := model.Channel{Name: "late-delete-" + tc.name, Enabled: true, Model: "late-delete-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "late-key"}}}
			if err := ChannelCreate(&ch, ctx); err != nil {
				t.Fatal(err)
			}
			gate, gatedCtx, uninstall := installChannelQueryGate(t, "channels", 0)
			defer func() {
				gate.open()
				uninstall()
			}()
			done := make(chan error, 1)
			go func() { done <- tc.refresh(gatedCtx, ch.ID) }()
			gate.waitParked(t)

			// Delete commits while the refresh holds a pre-delete SELECT snapshot.
			if err := ChannelDel(ch.ID, ctx); err != nil {
				t.Fatalf("delete channel: %v", err)
			}
			gate.open()
			if err := <-done; err != nil {
				t.Fatalf("refresh returned error: %v", err)
			}
			if _, err := ChannelGet(ch.ID, ctx); err == nil {
				t.Fatalf("deleted channel %d was resurrected in cache", ch.ID)
			}
			var count int64
			if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", ch.ID).Count(&count).Error; err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("deleted channel %d still in DB: count=%d", ch.ID, count)
			}
			list, err := ChannelList(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, listed := range list {
				if listed.ID == ch.ID {
					t.Fatalf("deleted channel %d reappeared in ChannelList", ch.ID)
				}
			}
		})
	}
}

func TestChannelRefreshPreservesUnflushedSiblingKeyRuntime(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{
		Name: "dirty-sibling", Enabled: true, Model: "dirty-model",
		Keys: []model.ChannelKey{
			{Enabled: true, ChannelKey: "dirty-key-A", Remark: "A"},
			{Enabled: true, ChannelKey: "dirty-key-B", Remark: "B"},
		},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	current, err := ChannelGet(ch.ID, ctx)
	if err != nil || len(current.Keys) != 2 {
		t.Fatalf("load initial: %v %+v", err, current)
	}
	keyA, keyB := current.Keys[0], current.Keys[1]
	usedAt := int64(1718000123)
	if err := ChannelKeyRecordUse(keyB, 429, usedAt, 7.5); err != nil {
		t.Fatal(err)
	}
	// Rotate sibling A; its refresh reads B's stale DB row while B's runtime
	// increment is still only in the cache (not flushed).
	rev := current.ConfigRevision
	nextA := "dirty-key-A2"
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: keyA.ID, ChannelKey: &nextA}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSiblingB := func(stage string) {
		t.Helper()
		got, err := ChannelGet(ch.ID, ctx)
		if err != nil {
			t.Fatalf("%s: ChannelGet: %v", stage, err)
		}
		var liveB *model.ChannelKey
		for i := range got.Keys {
			if got.Keys[i].ID == keyB.ID {
				liveB = &got.Keys[i]
			}
		}
		if liveB == nil || liveB.TotalCost != 7.5 || liveB.StatusCode != 429 || liveB.LastUseTimeStamp != usedAt || liveB.CredentialGeneration != keyB.CredentialGeneration {
			t.Fatalf("%s: unflushed sibling B runtime was lost: %+v", stage, liveB)
		}
		cached, ok := channelKeyCache.Get(keyB.ID)
		if !ok || cached.TotalCost != 7.5 || cached.StatusCode != 429 || cached.LastUseTimeStamp != usedAt {
			t.Fatalf("%s: key cache lost B runtime: %+v ok=%v", stage, cached, ok)
		}
	}
	assertSiblingB("after sibling rotation refresh")
	if updated.Keys[1].TotalCost != 7.5 || updated.Keys[1].StatusCode != 429 {
		t.Fatalf("rotation response lost B runtime: %+v", updated.Keys[1])
	}
	// A full cache refresh at the same revision must not wipe the dirty sibling either.
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	assertSiblingB("after full refresh")
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	var rowB model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&rowB, keyB.ID).Error; err != nil {
		t.Fatal(err)
	}
	if rowB.TotalCost != 7.5 || rowB.StatusCode != 429 || rowB.LastUseTimeStamp != usedAt {
		t.Fatalf("dirty sibling was never flushed after refresh: %+v", rowB)
	}
}

func TestChannelListReadBarrierCoversCommitAndCacheRefresh(t *testing.T) {
	ctx := setupChannelImportTest(t)
	vip := planBySlug(t, ctx, "vip")
	ch := model.Channel{Name: "barrier-channel", Enabled: true, Model: "barrier-model"}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	// Park channelRefreshCacheByID's SELECT (second channels query in ChannelUpdate:
	// the first is lockChannelTx inside the transaction) after commit, before publish.
	gate, gatedCtx, uninstall := installChannelQueryGate(t, "channels", 1)
	defer func() {
		gate.open()
		uninstall()
	}()
	done := make(chan error, 1)
	go func() {
		rev := ch.ConfigRevision
		_, err := ChannelUpdate(&model.ChannelUpdateRequest{
			ID: ch.ID, ExpectedRevision: &rev,
			AccessPlanIDs: channelPlanIDsPtr(vip.ID),
		}, gatedCtx)
		done <- err
	}()
	gate.waitParked(t)
	// Writer is parked after commit before cache refresh and still holds the barrier.
	if channelAccessPlanReadMu.TryRLock() {
		channelAccessPlanReadMu.RUnlock()
		t.Fatal("writer must hold channelAccessPlanReadMu across commit + cache refresh")
	}
	gate.open()
	if err := <-done; err != nil {
		t.Fatalf("update: %v", err)
	}
	listed := channelPlanListedChannel(t, ctx, ch.ID)
	if listed.ConfigRevision != ch.ConfigRevision+1 {
		t.Fatalf("revision = %d, want %d", listed.ConfigRevision, ch.ConfigRevision+1)
	}
	if len(listed.AccessPlanIDs) != 1 || listed.AccessPlanIDs[0] != vip.ID {
		t.Fatalf("membership projection = %v, want [%d]", listed.AccessPlanIDs, vip.ID)
	}
	got, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConfigRevision != listed.ConfigRevision || len(got.AccessPlanIDs) != 1 || got.AccessPlanIDs[0] != vip.ID {
		t.Fatalf("ChannelGet torn snapshot: %+v", got)
	}
}
