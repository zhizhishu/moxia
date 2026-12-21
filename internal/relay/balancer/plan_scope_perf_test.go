package balancer

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// Frozen pre-bucketing rotation and enclosing tiered candidate ordering.
func refPlanRotateLevelScoped(planID int, level []model.GroupItem) []model.GroupItem {
	if len(level) <= 1 {
		return append([]model.GroupItem(nil), level...)
	}
	start := int((atomic.AddUint64(planRoundRobinCounterForItems(planID, level), 1) - 1) % uint64(len(level)))
	healthy := make([]model.GroupItem, 0, len(level))
	unhealthy := make([]model.GroupItem, 0)
	for offset := 0; offset < len(level); offset++ {
		item := level[(start+offset)%len(level)]
		if planRotateHealthy(item) {
			healthy = append(healthy, item)
		} else {
			unhealthy = append(unhealthy, item)
		}
	}
	sort.SliceStable(unhealthy, func(i, j int) bool { return spreadTier(unhealthy[i]) < spreadTier(unhealthy[j]) })
	return append(healthy, unhealthy...)
}

func refPlanCandidates(b *PlanRotate, items []model.GroupItem) []model.GroupItem {
	if len(items) == 0 {
		return nil
	}
	sorted := make([]model.GroupItem, len(items))
	copy(sorted, items)
	sort.SliceStable(sorted, func(i, j int) bool {
		if b.Tiered && sorted[i].Priority != sorted[j].Priority {
			return sorted[i].Priority > sorted[j].Priority
		}
		if sorted[i].ChannelID != sorted[j].ChannelID {
			return sorted[i].ChannelID < sorted[j].ChannelID
		}
		return sorted[i].ModelName < sorted[j].ModelName
	})
	result := make([]model.GroupItem, 0, len(sorted))
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) && (!b.Tiered || sorted[end].Priority == sorted[start].Priority) {
			end++
		}
		result = append(result, refPlanRotateLevelScoped(b.PlanID, sorted[start:end])...)
		start = end
	}
	return result
}

func planPerfStats(tier, variant int) model.RoutingRuntimeStats {
	s := model.RoutingRuntimeStats{AvailableKeyCount: 2, HealthyKeyCount: 1}
	switch tier {
	case 1:
		s.InFlight = 1
	case 2:
		switch variant % 4 {
		case 0:
			s.CooldownRemainingMs = 10
		case 1:
			s.ConsecutiveFailures = spreadFailureDemoteThreshold
		case 2:
			s.MaxConcurrent, s.PendingSelections = 2, 2
		case 3:
			s.RPMLimit, s.RecentRequestCount = 3, 3
		}
	case 3:
		s.CircuitTripped = true
		s.CooldownRemainingMs = 10
	case 4:
		s.AvailableKeyCount, s.HealthyKeyCount = 0, 0
		s.CircuitTripped = true
	}
	return s
}

func planPerfLevel(n int, shape string, rng *rand.Rand) []model.GroupItem {
	items := make([]model.GroupItem, n)
	for i := range items {
		tier := i % 5
		switch shape {
		case "Healthy":
			tier = i % 2
		case "Unavailable":
			tier = 3
		case "Random":
			tier = rng.Intn(5)
		}
		items[i] = model.GroupItem{ID: i + 1, Priority: rng.Intn(4), ChannelID: rng.Intn(6) + 1,
			ModelName: fmt.Sprintf("plan-perf-local-%d", rng.Intn(3)), Weight: rng.Intn(20),
			UpstreamResolved: i%2 == 0, RoutingStats: planPerfStats(tier, i)}
	}
	return items
}

func TestPlanRotateOrderAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewSource(61303))
	plans := []int{11, -3, 12, 0, 11, 12, -1, 11}
	shapes := []string{"Healthy", "Unavailable", "Interleaved", "Random"}
	sizes := []int{0, 1, 2, 5, 8, 15, 16, 17, 33}
	for k := 0; k < 1500; k++ {
		level := planPerfLevel(sizes[rng.Intn(len(sizes))], shapes[k%len(shapes)], rng)
		if k%29 == 0 {
			level = nil
		}
		input := slices.Clone(level)
		initial := rng.Uint64()
		if k%17 == 0 {
			initial = ^uint64(0) - 1 // include wraparound
		}
		// Replay both versions from independent counters, including the shared
		// nonpositive-plan cursor. Never advance the reference using candidate state.
		replay := func(fn func(int, []model.GroupItem) []model.GroupItem) ([][]model.GroupItem, []uint64) {
			keys := make([]string, 0, 3)
			counters := make([]*uint64, 0, 3)
			for _, p := range []int{0, 11, 12} {
				key := planRoundRobinCounterKey(p, level)
				counter := new(uint64)
				*counter = initial + uint64(p)
				roundRobinCounters.Store(key, counter)
				keys, counters = append(keys, key), append(counters, counter)
			}
			defer func() {
				for _, key := range keys {
					roundRobinCounters.Delete(key)
				}
			}()
			var rounds [][]model.GroupItem
			for _, p := range plans {
				rounds = append(rounds, fn(p, level))
			}
			ticks := make([]uint64, len(counters))
			for i, counter := range counters {
				ticks[i] = atomic.LoadUint64(counter)
			}
			return rounds, ticks
		}
		want, ticks := replay(refPlanRotateLevelScoped)
		got, clock := replay(planRotateLevelScoped)
		if !reflect.DeepEqual(want, got) || !slices.Equal(ticks, clock) || !reflect.DeepEqual(input, level) {
			t.Fatalf("case %d, n=%d: ordered snapshots, input, or next cursor differs", k, len(level))
		}
		if len(level) != 0 {
			got[0][0].ID = -42
			if !reflect.DeepEqual(level, input) {
				t.Fatalf("case %d: output aliases input", k)
			}
		}
	}
	if rotateBucket(-1) >= 0 || rotateBucket(5) >= 0 {
		t.Fatal("unknown tier must enter comparison fallback")
	}
}

var planOrderHotSink []model.GroupItem

func BenchmarkPlanRotateLevel(b *testing.B) {
	for _, n := range []int{1, 8, 64, 512} {
		for _, shape := range []string{"Healthy", "Unavailable", "Interleaved", "Random"} {
			level := planPerfLevel(n, shape, rand.New(rand.NewSource(198)))
			for _, impl := range []struct {
				name string
				fn   func(int, []model.GroupItem) []model.GroupItem
			}{{"Ref", refPlanRotateLevelScoped}, {"New", planRotateLevelScoped}} {
				b.Run(fmt.Sprintf("N%d/%s/%s", n, shape, impl.name), func(b *testing.B) {
					key := planRoundRobinCounterKey(61303, level)
					roundRobinCounters.Delete(key)
					b.Cleanup(func() { roundRobinCounters.Delete(key) })
					b.ReportAllocs()
					for b.Loop() {
						planOrderHotSink = impl.fn(61303, level)
					}
				})
			}
		}
	}
}

func BenchmarkPlanRotateCandidates(b *testing.B) {
	for _, n := range []int{1, 8, 64, 512} {
		for _, shape := range []string{"Healthy", "Unavailable", "Interleaved", "Random"} {
			for _, tiered := range []bool{false, true} {
				input := planPerfLevel(n, shape, rand.New(rand.NewSource(198)))
				for i := range input {
					input[i].Priority = i / 4
				}
				plan := &PlanRotate{PlanID: 61304, Tiered: tiered}
				for _, impl := range []struct {
					name string
					fn   func(*PlanRotate, []model.GroupItem) []model.GroupItem
				}{{"Ref", refPlanCandidates}, {"New", (*PlanRotate).Candidates}} {
					b.Run(fmt.Sprintf("N%d/%s/Tiered%t/%s", n, shape, tiered, impl.name), func(b *testing.B) {
						// Prime this benchmark's keys and zero just its counters before timing.
						impl.fn(plan, input)
						var keys []string
						roundRobinCounters.Range(func(k, v any) bool {
							key := k.(string)
							if strings.HasPrefix(key, "plan:61304|") {
								atomic.StoreUint64(v.(*uint64), 0)
								keys = append(keys, key)
							}
							return true
						})
						b.Cleanup(func() {
							for _, key := range keys {
								roundRobinCounters.Delete(key)
							}
						})
						b.ReportAllocs()
						for b.Loop() {
							planOrderHotSink = impl.fn(plan, input)
						}
					})
				}
			}
		}
	}
}
