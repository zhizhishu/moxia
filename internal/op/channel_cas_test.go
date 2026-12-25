package op

import (
	"errors"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func casIntPtr(v int) *int { return &v }

func casStrPtr(v string) *string { return &v }

func TestChannelUpdateConcurrentSameRevisionOnlyOneSucceeds(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{Name: "cas-race", Enabled: true, Model: "cas-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "cas-key"}}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	if ch.ConfigRevision != 1 || ch.CredentialGeneration != 1 {
		t.Fatalf("new channel must start at 1/1, got %d/%d", ch.ConfigRevision, ch.CredentialGeneration)
	}
	rev := ch.ConfigRevision
	names := []string{"cas-race-a", "cas-race-b"}
	type result struct {
		err error
		ch  *model.Channel
	}
	results := make(chan result, len(names))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, name := range names {
		name := name
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
				ID: ch.ID, ExpectedRevision: &rev, Name: casStrPtr(name),
			}, ctx)
			results <- result{err: err, ch: updated}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	var winner *model.Channel
	for res := range results {
		switch {
		case res.err == nil:
			successes++
			winner = res.ch
		case errors.Is(res.err, ErrChannelRevisionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent update error: %v", res.err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("same-revision concurrent updates: success=%d conflict=%d, want 1/1", successes, conflicts)
	}
	stored, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ConfigRevision != 2 || winner == nil || stored.Name != winner.Name {
		t.Fatalf("winner/cache mismatch: stored=%+v winner=%+v", stored, winner)
	}
	var row model.Channel
	if err := db.GetDB().WithContext(ctx).First(&row, ch.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ConfigRevision != 2 || row.Name != stored.Name {
		t.Fatalf("DB/cache mismatch after CAS race: row=%+v cache=%+v", row, stored)
	}
}

func TestChannelUpdateAccessPlanFailureRollsBackWholeUpdate(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	ch := model.Channel{
		Name: "cas-rollback", Enabled: true, Model: "cas-rollback-model",
		Keys:          []model.ChannelKey{{Enabled: true, ChannelKey: "old-key"}},
		AccessPlanIDs: []int{vip.ID},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	before, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	beforeRev := before.ConfigRevision
	beforeGen := before.CredentialGeneration
	beforeKeys := len(before.Keys)
	beforeRows := channelPlanStoredIDs(t, ctx, ch.ID)

	_, err = ChannelUpdate(&model.ChannelUpdateRequest{
		ID:               ch.ID,
		ExpectedRevision: &beforeRev,
		Name:             casStrPtr("cas-rollback-renamed"),
		KeysToAdd:        []model.ChannelKeyAddRequest{{Enabled: true, ChannelKey: "new-key"}},
		AccessPlanIDs:    channelPlanIDsPtr(999999),
	}, ctx)
	if !errors.Is(err, ErrInvalidChannelAccessPlans) {
		t.Fatalf("want ErrInvalidChannelAccessPlans, got %v", err)
	}
	after, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != before.Name || after.ConfigRevision != beforeRev || after.CredentialGeneration != beforeGen || len(after.Keys) != beforeKeys {
		t.Fatalf("failed plan binding must roll back channel patch/keys: before=%+v after=%+v", before, after)
	}
	if rows := channelPlanStoredIDs(t, ctx, ch.ID); len(rows) != len(beforeRows) || rows[0] != beforeRows[0] {
		t.Fatalf("failed update changed memberships: before=%v after=%v", beforeRows, rows)
	}
	var dbRow model.Channel
	if err := db.GetDB().WithContext(ctx).First(&dbRow, ch.ID).Error; err != nil {
		t.Fatal(err)
	}
	if dbRow.Name != before.Name || dbRow.ConfigRevision != beforeRev || dbRow.CredentialGeneration != beforeGen {
		t.Fatalf("failed update leaked DB changes: %+v", dbRow)
	}
}

func TestChannelCredentialGenerationABAAndSiblingKeyIsolation(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{
		Name: "aba-channel", Enabled: true, Model: "aba-model",
		Keys: []model.ChannelKey{
			{Enabled: true, ChannelKey: "material-A", Remark: "A"},
			{Enabled: true, ChannelKey: "material-B", Remark: "sibling"},
		},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	current, err := ChannelGet(ch.ID, ctx)
	if err != nil || len(current.Keys) != 2 {
		t.Fatalf("load initial channel: %v %+v", err, current)
	}
	keyA, keyB := current.Keys[0], current.Keys[1]
	if keyA.CredentialGeneration != 1 || keyB.CredentialGeneration != 1 {
		t.Fatalf("new keys must start at generation 1: A=%d B=%d", keyA.CredentialGeneration, keyB.CredentialGeneration)
	}
	usedAt := int64(1700000000)
	if err := ChannelKeyRecordUse(keyA, 429, usedAt, 3.5); err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeyRecordUse(keyB, 429, usedAt, 7.5); err != nil {
		t.Fatal(err)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	oldA, _ := channelKeyCache.Get(keyA.ID)
	oldB, _ := channelKeyCache.Get(keyB.ID)

	// A -> B: channel generation 2; only A's key generation advances.
	rev := current.ConfigRevision
	nextB := "material-B2"
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: keyA.ID, ChannelKey: &nextB}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ConfigRevision != 2 || updated.CredentialGeneration != 2 {
		t.Fatalf("A->B revision/gen = %d/%d, want 2/2", updated.ConfigRevision, updated.CredentialGeneration)
	}
	keyAAfterB := updated.Keys[0]
	keyBAfter := updated.Keys[1]
	if keyAAfterB.CredentialGeneration != 2 || keyAAfterB.TotalCost != 0 || keyAAfterB.StatusCode != 0 {
		t.Fatalf("rotated key must reset its own stats and advance generation: %+v", keyAAfterB)
	}
	if keyBAfter.CredentialGeneration != 1 || keyBAfter.TotalCost != 7.5 || keyBAfter.StatusCode != 429 {
		t.Fatalf("sibling key must not be reset or re-generated: %+v", keyBAfter)
	}

	// B -> A (ABA): channel generation 3, key generation 3; old A snapshot gen1 must be ignored.
	rev = updated.ConfigRevision
	backA := "material-A"
	updated, err = ChannelUpdate(&model.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: keyA.ID, ChannelKey: &backA}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ConfigRevision != 3 || updated.CredentialGeneration != 3 {
		t.Fatalf("A->B->A revision/gen = %d/%d, want 3/3", updated.ConfigRevision, updated.CredentialGeneration)
	}
	liveA := updated.Keys[0]
	if liveA.ChannelKey != "material-A" || liveA.CredentialGeneration != 3 {
		t.Fatalf("ABA returned material must still carry generation 3: %+v", liveA)
	}
	if updated.Keys[1].CredentialGeneration != 1 || updated.Keys[1].TotalCost != 7.5 {
		t.Fatalf("sibling key changed during ABA rotation: %+v", updated.Keys[1])
	}

	// Late results from the old generation-1 A snapshot must not apply to the revived A.
	if err := ChannelKeyRecordUse(oldA, 200, usedAt+10, 99); err != nil {
		t.Fatal(err)
	}
	if got, _ := channelKeyCache.Get(liveA.ID); got.StatusCode != 0 || got.TotalCost != 0 || got.CredentialGeneration != 3 {
		t.Fatalf("old A generation leaked into revived A: %+v", got)
	}
	// A sibling's old generation-1 snapshot is still its current identity and must apply.
	if err := ChannelKeyRecordUse(oldB, 200, usedAt+11, 1.25); err != nil {
		t.Fatal(err)
	}
	if got, _ := channelKeyCache.Get(keyB.ID); got.TotalCost != 8.75 || got.StatusCode != 200 || got.CredentialGeneration != 1 {
		t.Fatalf("sibling late result was wrongly dropped: %+v", got)
	}
	// The current A generation accepts its own result.
	if err := ChannelKeyRecordUse(liveA, 200, usedAt+12, 2.5); err != nil {
		t.Fatal(err)
	}
	if got, _ := channelKeyCache.Get(liveA.ID); got.TotalCost != 2.5 || got.StatusCode != 200 || got.CredentialGeneration != 3 {
		t.Fatalf("current A result not applied: %+v", got)
	}
	if err := ChannelKeySaveDB(ctx); err != nil {
		t.Fatal(err)
	}
	// Restart simulation: reload caches from DB and verify generation/revision persisted.
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ConfigRevision != 3 || reloaded.CredentialGeneration != 3 || reloaded.Keys[0].CredentialGeneration != 3 || reloaded.Keys[1].CredentialGeneration != 1 {
		t.Fatalf("restart lost revisions/generations: %+v", reloaded)
	}
}

func TestChannelBaseURLDelayMergeAndStaleGeneration(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{
		Name: "delay-channel", Enabled: true, Model: "delay-model",
		BaseUrls: []model.BaseUrl{{URL: "https://one.example", Delay: 0}, {URL: "https://two.example", Delay: 10}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "delay-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	current, _ := ChannelGet(ch.ID, ctx)
	gen := current.CredentialGeneration
	if err := ChannelBaseUrlUpdateAtGeneration(ch.ID, []model.BaseUrl{
		{URL: "https://one.example", Delay: 123},
		{URL: "https://ghost.example", Delay: 55},
	}, gen); err != nil {
		t.Fatal(err)
	}
	got, _ := ChannelGet(ch.ID, ctx)
	if len(got.BaseUrls) != 2 || got.BaseUrls[0].Delay != 123 || got.BaseUrls[1].Delay != 10 || got.BaseUrls[1].URL != "https://two.example" {
		t.Fatalf("delay merge must only update still-existing URLs: %+v", got.BaseUrls)
	}
	rev := got.ConfigRevision
	newKey := "delay-key-2"
	rotated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: got.Keys[0].ID, ChannelKey: &newKey}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Paused old probe result (gen1) resumes after rotation: must be dropped.
	if err := ChannelBaseUrlUpdateAtGeneration(ch.ID, []model.BaseUrl{{URL: "https://one.example", Delay: 999}}, gen); err != nil {
		t.Fatal(err)
	}
	got, _ = ChannelGet(ch.ID, ctx)
	if got.BaseUrls[0].Delay != 123 {
		t.Fatalf("stale probe overwrote newer cache: %+v", got.BaseUrls)
	}
	// New generation result applies.
	if err := ChannelBaseUrlUpdateAtGeneration(ch.ID, []model.BaseUrl{{URL: "https://one.example", Delay: 321}}, rotated.CredentialGeneration); err != nil {
		t.Fatal(err)
	}
	got, _ = ChannelGet(ch.ID, ctx)
	if got.BaseUrls[0].Delay != 321 {
		t.Fatalf("current generation probe did not apply: %+v", got.BaseUrls)
	}
}

func TestChannelCachePublishRejectsStaleSnapshot(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{Name: "publish-channel", Enabled: true, Model: "publish-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "publish-key"}}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	newerPtr, _ := ChannelGet(ch.ID, ctx)
	newer := *newerPtr
	newer.ConfigRevision = 5
	newer.CredentialGeneration = 2
	newer.Name = "newer"
	newer.Keys = []model.ChannelKey{{ID: newer.Keys[0].ID, ChannelID: ch.ID, Enabled: true, ChannelKey: "new-key", CredentialGeneration: 2}}
	older := newer
	older.ConfigRevision = 4
	older.Name = "older"
	older.Keys = []model.ChannelKey{{ID: newer.Keys[0].ID, ChannelID: ch.ID, Enabled: true, ChannelKey: "old-key", CredentialGeneration: 1}}
	channelCachePublishMu.Lock()
	if !publishChannelSnapshotLocked(newer) {
		channelCachePublishMu.Unlock()
		t.Fatal("newer snapshot must publish")
	}
	if publishChannelSnapshotLocked(older) {
		channelCachePublishMu.Unlock()
		t.Fatal("stale snapshot must be rejected")
	}
	channelCachePublishMu.Unlock()
	got, _ := ChannelGet(ch.ID, ctx)
	if got.Name != "newer" || got.ConfigRevision != 5 || got.Keys[0].ChannelKey != "new-key" {
		t.Fatalf("stale snapshot overwrote channel cache: %+v", got)
	}
	if key, ok := channelKeyCache.Get(newer.Keys[0].ID); !ok || key.ChannelKey != "new-key" || key.CredentialGeneration != 2 {
		t.Fatalf("stale snapshot overwrote key cache: %+v ok=%v", key, ok)
	}
}

func TestChannelCSVUpdateHonorsCAS(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{Name: "csv-cas", Enabled: true, Model: "old-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "csv-old"}}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	oldSnapshot, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	rev := oldSnapshot.ConfigRevision
	if _, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: ch.ID, ExpectedRevision: &rev, Name: casStrPtr("csv-cas-newer")}, ctx); err != nil {
		t.Fatal(err)
	}
	row := normalizedChannelCSVRow{Type: ch.Type, Name: ch.Name, BaseURL: "https://csv.example", APIKey: "csv-new", Model: "csv-model"}
	if _, err := updateChannelFromCSV(ctx, *oldSnapshot, row, model.ChannelCSVImportOptions{}); !errors.Is(err, ErrChannelRevisionConflict) {
		t.Fatalf("CSV stale snapshot must fail CAS, got %v", err)
	}
	got, _ := ChannelGet(ch.ID, ctx)
	if got.Name != "csv-cas-newer" || got.Model != "old-model" {
		t.Fatalf("stale CSV update overwrote newer channel: %+v", got)
	}
}

func TestChannelEnableCASConflict(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := model.Channel{Name: "enable-cas", Enabled: true, Model: "enable-model"}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	rev := ch.ConfigRevision
	if _, err := ChannelEnabledWithRevision(ch.ID, false, &rev, ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ChannelEnabledWithRevision(ch.ID, true, &rev, ctx); !errors.Is(err, ErrChannelRevisionConflict) {
		t.Fatalf("stale enable must conflict, got %v", err)
	}
	got, _ := ChannelGet(ch.ID, ctx)
	if got.Enabled || got.ConfigRevision != rev+1 {
		t.Fatalf("enable CAS state wrong: %+v", got)
	}
}
