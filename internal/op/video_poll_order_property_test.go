package op

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

type pollOrderRow struct {
	id, stamp int64
	done      bool
}

// Select one minimum at a time. Do not use the production query or any of
// its sorting/filtering helpers to decide which IDs the query should return.
func pollOrderOracle(rows []pollOrderRow, b int) []int {
	var picked []int
	used := make([]bool, len(rows))
	for len(picked) < b {
		best := -1
		for j, row := range rows {
			if row.done || used[j] {
				continue
			}
			if best < 0 || row.stamp < rows[best].stamp || (row.stamp == rows[best].stamp && row.id > rows[best].id) {
				best = j
			}
		}
		if best < 0 {
			break
		}
		used[best] = true
		picked = append(picked, best)
	}
	return picked
}

func TestVideoPollOrderTimelineProperty(t *testing.T) {
	const seed = 505061
	r := rand.New(rand.NewSource(seed))
	var empty, tied, polledNotAdvanced, laterThanListed, reachedBound int
	for i := 0; i < 1000; i++ {
		b := []int{1, 2, 100}[i%3]
		n := []int{b - 1, b, b + 1, 2 * b, 201 + r.Intn(16)}[(i/3)%5]
		rows := make([]pollOrderRow, n)
		for j := range rows {
			rows[j] = pollOrderRow{id: int64(j + 1), stamp: int64(r.Intn(5)), done: r.Intn(5) == 0}
		}
		if n == 0 {
			if len(pollOrderOracle(rows, b)) != 0 {
				t.Fatal("empty queue selected a task")
			}
			empty++
			continue
		}
		j := r.Intn(n)
		rows[j].done = false
		target := rows[j]
		ahead := 0
		for _, row := range rows {
			if !row.done && (row.stamp < target.stamp || (row.stamp == target.stamp && row.id > target.id)) {
				ahead++
				if row.stamp == target.stamp {
					tied++
				}
			}
		}
		// The round visits its ordered prefix without exclusion or early
		// abort, no backdated insertions occur, and every visited row leaves
		// or is durably touched strictly later. Only then does the bound hold.
		expected := ahead/b + 1
		firstListed, firstPolled, firstAdvanced := 0, 0, 0
		for round := 1; round <= expected; round++ {
			window := pollOrderOracle(rows, b)
			if len(window) == 0 {
				t.Fatalf("seed=%d sample=%d empty queue", seed, i)
			}
			for _, k := range window {
				if k == j {
					firstListed, firstPolled = round, round
				}
				rows[k].stamp = int64(10 + round)
				if r.Intn(4) == 0 {
					rows[k].done = true
					if k == j {
						firstAdvanced = round
					}
				}
			}
			if firstPolled != 0 {
				break
			}
		}
		if firstListed != expected || firstPolled != expected || (firstAdvanced != 0 && firstAdvanced != firstPolled) {
			t.Fatalf("seed=%d sample=%d target=%d ahead=%d B=%d listed/polled/advanced=%d/%d/%d",
				seed, i, target.id, ahead, b, firstListed, firstPolled, firstAdvanced)
		}
		if firstAdvanced == 0 {
			polledNotAdvanced++
		}
		if expected > 1 {
			reachedBound++
		}

		// Budget-abort negative control: listing is not service. If the
		// target is listed twice but the first round has no budget, it can
		// be polled later than its first appearance even with zero arrivals.
		if i%19 == 0 {
			x := []pollOrderRow{{id: 1, stamp: 1}}
			listed, polled := 0, 0
			for round, budget := range []int{0, 1} {
				q := pollOrderOracle(x, 1)
				if len(q) != 1 {
					t.Fatal("single target missing")
				}
				if listed == 0 {
					listed = round + 1
				}
				for _, k := range q[:budget] {
					polled = round + 1
					x[k].stamp = 9
				}
			}
			if listed != 1 || polled != 2 {
				t.Fatal("budget counterexample lost")
			}
			laterThanListed++
		}
	}
	if empty*tied == 0 || polledNotAdvanced == 0 || laterThanListed == 0 || reachedBound == 0 {
		t.Fatalf("witness empty/tie/no-change/abort/later round=%d/%d/%d/%d/%d", empty, tied, polledNotAdvanced, laterThanListed, reachedBound)
	}
}

func TestVideoPollOrderSQLiteDifferentialProperty(t *testing.T) {
	newVideoTaskTestDB(t)
	ctx := t.Context()
	r := rand.New(rand.NewSource(505062))
	var rows []pollOrderRow
	var names []string
	add := func(idx int) {
		status := []model.VideoTaskStatus{model.VideoTaskSubmitted, model.VideoTaskQueued, model.VideoTaskSuccess, model.VideoTaskFailure, model.VideoTaskUnknown}[idx%5]
		ts := int64(100 + r.Intn(5))
		name := fmt.Sprintf("poll-order-%d", idx)
		row := model.VideoTask{UpstreamTaskID: name, Status: status, UpdatedAt: ts, CreatedAt: 99,
			Progress: "fixture-progress", OwnerUserID: 4, ChannelID: 7, Model: "fixture-video"}
		if err := VideoTaskCreate(ctx, &row); err != nil {
			t.Fatal(err)
		}
		if idx%8 == 0 {
			if err := db.GetDB().Model(&model.VideoTask{}).Where("id = ?", row.ID).UpdateColumn("status", nil).Error; err != nil {
				t.Fatal(err)
			}
			status = ""
		}
		rows = append(rows, pollOrderRow{id: row.ID, stamp: ts, done: status == model.VideoTaskSuccess || status == model.VideoTaskFailure})
		names = append(names, name)
	}
	for i := 0; i < 18; i++ {
		add(i)
	}
	for step := 0; step < 36; step++ {
		if step%7 == 0 {
			add(len(rows))
		}
		b := []int{1, 2, 100}[step%3]
		want := pollOrderOracle(rows, b)
		got, err := VideoTaskListUnfinished(ctx, b)
		if err != nil {
			t.Fatal(err)
		}
		var wantIDs, gotIDs []int64
		for _, w := range want {
			wantIDs = append(wantIDs, rows[w].id)
		}
		for _, g := range got {
			gotIDs = append(gotIDs, g.ID)
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("seed=505062 step=%d got=%v want=%v", step, gotIDs, wantIDs)
		}
		for k, w := range want {
			if got[k].UpdatedAt != rows[w].stamp {
				t.Fatalf("step=%d id=%d stamp=%d want=%d", step, got[k].ID, got[k].UpdatedAt, rows[w].stamp)
			}
		}
		if len(want) == 0 || step%6 == 0 {
			continue
		} // simulated budget stop, no write
		k := want[r.Intn(len(want))]
		before, err := VideoTaskGetByUpstreamID(ctx, names[k])
		if err != nil || before == nil {
			t.Fatalf("read baseline: %v", err)
		}
		if step%5 == 0 {
			ok, err := VideoTaskStatusCAS(ctx, before.ID, before.Status, model.VideoTaskSuccess, nil)
			if err != nil || !ok {
				t.Fatalf("step=%d terminal CAS: %t %v", step, ok, err)
			}
			rows[k].done = true
			continue
		}
		ts := int64(110 + step/2)
		if err := VideoTaskTouchPolled(ctx, before.ID, ts); err != nil {
			t.Fatal(err)
		}
		after, err := VideoTaskGetByUpstreamID(ctx, names[k])
		before.UpdatedAt = ts
		if err != nil || !reflect.DeepEqual(after, before) {
			t.Fatalf("step=%d touch changed fields other than updated_at: before=%+v after=%+v err=%v", step, before, after, err)
		}
		rows[k].stamp = ts
	}
}
