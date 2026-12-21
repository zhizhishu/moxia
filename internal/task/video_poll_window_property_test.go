package task

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestVideoPollWindowRefillsAfterExcludedPrefix(t *testing.T) {
	ctx := setupVideoPollTestDB(t)
	excluded := map[int64]struct{}{}
	var freshID int64
	for i := 0; i <= 100; i++ {
		row := model.VideoTask{UpstreamTaskID: fmt.Sprintf("window-%d", i), UpdatedAt: int64(100 + i), Status: model.VideoTaskQueued}
		if err := op.VideoTaskCreate(ctx, &row); err != nil {
			t.Fatal(err)
		}
		if i < 100 {
			excluded[row.ID] = struct{}{}
		} else {
			freshID = row.ID
		}
	}
	old, err := op.VideoTaskListUnfinished(ctx, 100)
	if err != nil || len(old) != 100 {
		t.Fatalf("old query: n=%d err=%v", len(old), err)
	}
	for _, row := range old {
		if _, skip := excluded[row.ID]; !skip {
			t.Fatal("negative control: limited prefix already contains a fresh row")
		}
	}
	batch, err := listVideoPollWindow(ctx, excluded)
	if err != nil || len(batch) != 1 || batch[0].ID != freshID {
		t.Fatalf("fresh=%d batch=%v err=%v", freshID, batch, err)
	}
}

func TestVideoPollWindowProperty(t *testing.T) {
	const seed = 505033
	r := rand.New(rand.NewSource(seed))
	var refilled, empty, full, noExclusion int
	for example := 0; example < 1000; example++ {
		n := []int{0, 99, 100, 101, 200, 300, 451}[example%7]
		ids := r.Perm(n)
		all := make([]model.VideoTask, n)
		skip := map[int64]struct{}{}
		for i, id := range ids {
			all[i].ID = int64(id + 1)
			if example%5 != 0 && len(skip) < 200 && (example%11 == 0 || r.Intn(3) == 0) {
				skip[all[i].ID] = struct{}{}
			}
		}
		var want []int64
		for i, row := range all {
			if _, excluded := skip[row.ID]; excluded {
				continue
			}
			want = append(want, row.ID)
			if i >= 100 {
				refilled++
			}
			if len(want) == 100 {
				break
			}
		}
		limit := videoPollReadLimit(len(skip))
		if limit != 100+len(skip) || limit > 300 {
			t.Fatalf("seed=%d example=%d limit=%d skip=%d", seed, example, limit, len(skip))
		}
		got := selectVideoPollWindow(all[:min(limit, len(all))], skip)
		var idsGot []int64
		for _, row := range got {
			idsGot = append(idsGot, row.ID)
		}
		if !slices.Equal(idsGot, want) {
			t.Fatalf("seed=%d example=%d got=%v want=%v", seed, example, idsGot, want)
		}
		if len(got) == 0 {
			empty++
		}
		if len(got) == 100 {
			full++
		}
		if len(skip) == 0 {
			noExclusion++
		}
	}
	if refilled == 0 || empty == 0 || full == 0 || noExclusion == 0 || videoPollReadLimit(999) != 300 {
		t.Fatalf("refill/empty/full/no E=%d/%d/%d/%d", refilled, empty, full, noExclusion)
	}
}
