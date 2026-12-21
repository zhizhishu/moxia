package policyscope

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Frozen pre-index decision tree, mode handling and membership scans.
func refScopeHasIncludes(s Scope) bool {
	for _, id := range s.ChannelIDs {
		if id > 0 {
			return true
		}
	}
	for _, id := range s.PlanIDs {
		if id > 0 {
			return true
		}
	}
	for _, pair := range s.PlanChannels {
		if pair.PlanID > 0 && pair.ChannelID > 0 {
			return true
		}
	}
	return false
}

func refScopeMode(s Scope) string {
	switch strings.ToLower(strings.TrimSpace(s.Scope)) {
	case ScopeGlobal:
		return ScopeGlobal
	case ScopeChannels, scopeCustom:
		if !refScopeHasIncludes(s) {
			return ScopeOff
		}
		return ScopeChannels
	default:
		return ScopeOff
	}
}

func refScopeAllows(s Scope, planID, channelID int) bool {
	mode := refScopeMode(s)
	if mode == ScopeOff {
		return false
	}
	if planID > 0 && refScopeContainsID(s.ExcludePlanIDs, planID) {
		return false
	}
	if channelID > 0 && refScopeContainsID(s.ExcludeChannelIDs, channelID) {
		return false
	}
	if planID > 0 && channelID > 0 && refScopeContainsPair(s.ExcludePlanChannels, planID, channelID) {
		return false
	}
	if mode == ScopeGlobal {
		return true
	}
	if channelID > 0 && refScopeContainsID(s.ChannelIDs, channelID) {
		return true
	}
	if planID > 0 && refScopeContainsID(s.PlanIDs, planID) {
		return true
	}
	return planID > 0 && channelID > 0 && refScopeContainsPair(s.PlanChannels, planID, channelID)
}

func refScopeContainsID(ids []int, id int) bool {
	for _, value := range ids {
		if value == id {
			return true
		}
	}
	return false
}

func refScopeContainsPair(pairs []PlanChannelTarget, planID, channelID int) bool {
	for _, pair := range pairs {
		if pair.PlanID == planID && pair.ChannelID == channelID {
			return true
		}
	}
	return false
}

func TestCompiledScopeMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(61302))
	ids := func() []int {
		v := make([]int, rng.Intn(24))
		for i := range v {
			v[i] = rng.Intn(13) - 3
		}
		return v
	}
	pairs := func() []PlanChannelTarget {
		v := make([]PlanChannelTarget, rng.Intn(24))
		for i := range v {
			v[i] = PlanChannelTarget{rng.Intn(13) - 3, rng.Intn(13) - 3}
		}
		return v
	}
	modes := []string{"", "?", " off ", "GLOBAL", " Channels ", "custom"}
	for i := 0; i < 1500; i++ {
		s := Scope{Scope: modes[rng.Intn(len(modes))], PlanIDs: ids(), ChannelIDs: ids(), PlanChannels: pairs(),
			ExcludePlanIDs: ids(), ExcludeChannelIDs: ids(), ExcludePlanChannels: pairs()}
		v := s.Compile()
		for p := -1; p <= 10; p++ {
			for c := -1; c <= 10; c++ {
				want := refScopeAllows(s, p, c)
				if got := v.Allows(p, c); got != want || s.Allows(p, c) != want {
					t.Fatalf("matrix=%d p=%d c=%d compiled=%v scan=%v want=%v", i, p, c, got, s.Allows(p, c), want)
				}
			}
		}
	}
	for _, tc := range []struct {
		name string
		s    Scope
		want bool
	}{
		{"plan", Scope{Scope: "custom", PlanIDs: []int{7}}, true},
		{"channel", Scope{Scope: "channels", ChannelIDs: []int{9}}, true},
		{"pair", Scope{Scope: "channels", PlanChannels: []PlanChannelTarget{{7, 9}}}, true},
		{"excluded plan", Scope{Scope: "global", ExcludePlanIDs: []int{7}}, false},
		{"excluded channel", Scope{Scope: "channels", PlanIDs: []int{7}, ExcludeChannelIDs: []int{9}}, false},
		{"excluded pair", Scope{Scope: "channels", ChannelIDs: []int{9}, ExcludePlanChannels: []PlanChannelTarget{{7, 9}}}, false},
		{"dirty only", Scope{Scope: "channels", PlanChannels: []PlanChannelTarget{{7, -1}}}, false},
		{"off", Scope{Scope: "off", PlanIDs: []int{7}}, false},
		{"global", Scope{Scope: "global"}, true},
	} {
		v := tc.s.Compile()
		if got := v.Allows(7, 9); got != tc.want || refScopeAllows(tc.s, 7, 9) != tc.want {
			t.Fatalf("witness %s: got %v want %v", tc.name, got, tc.want)
		}
	}
	for _, n := range []int{1, scopeIndexThreshold - 1, scopeIndexThreshold, scopeIndexThreshold + 1, 4096} {
		s := scopeBenchMatrix(n)
		v := s.Compile()
		for _, tc := range scopeBenchQueries(n) {
			if got, want := v.Allows(tc.p, tc.c), refScopeAllows(s, tc.p, tc.c); got != want {
				t.Fatalf("n=%d/%s got=%v want=%v", n, tc.name, got, want)
			}
		}
		s.PlanIDs[0] = 999999
		if !v.Allows(1, 0) || v.Allows(999999, 0) {
			t.Fatalf("compiled view aliases source storage, n=%d", n)
		}
	}
}

// Separate ranges prevent an intended late lookup being masked by another column.
func scopeBenchMatrix(n int) Scope {
	s := Scope{Scope: ScopeChannels}
	for i := 1; i <= n; i++ {
		s.PlanIDs = append(s.PlanIDs, i)
		s.ChannelIDs = append(s.ChannelIDs, n+i)
		s.PlanChannels = append(s.PlanChannels, PlanChannelTarget{2*n + i, 3*n + i})
		s.ExcludePlanIDs = append(s.ExcludePlanIDs, 4*n+i)
		s.ExcludeChannelIDs = append(s.ExcludeChannelIDs, 5*n+i)
		s.ExcludePlanChannels = append(s.ExcludePlanChannels, PlanChannelTarget{6*n + i, 7*n + i})
	}
	return s
}

type scopeBenchQuery struct {
	name string
	p, c int
}

func scopeBenchQueries(n int) []scopeBenchQuery {
	return []scopeBenchQuery{{"Early", 4*n + 1, 1}, {"LastExclude", 7 * n, 8 * n},
		{"LastInclude", 3 * n, 4 * n}, {"Miss", 9*n + 1, 9*n + 1}}
}

var scopeHotSink bool
var scopeBuildSink CompiledScope

func BenchmarkCompiledScope(b *testing.B) {
	for _, n := range []int{0, 1, 8, 64, 512, 4096} {
		s := scopeBenchMatrix(n)
		v := s.Compile()
		b.Run(fmt.Sprintf("N%d/Compile", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				scopeBuildSink = s.Compile()
			}
		})
		for _, q := range scopeBenchQueries(n) {
			for _, impl := range []struct {
				name string
				fn   func(int, int) bool
			}{{"Ref", func(p, c int) bool { return refScopeAllows(s, p, c) }}, {"New", v.Allows}} {
				b.Run(fmt.Sprintf("N%d/%s/%s", n, q.name, impl.name), func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						scopeHotSink = impl.fn(q.p, q.c)
					}
				})
			}
		}
	}
}
