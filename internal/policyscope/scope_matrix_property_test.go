package policyscope_test

import (
	"math/rand/v2"
	"slices"
	"testing"

	ps "github.com/zhizhishu/moxia/internal/policyscope"
)

// Bit (p+1)*6+c+1 represents one query on [-1,4] x [-1,4].
// Paint entire rows, entire columns, or single cells from declarations.
const lane4Grid = uint64(1<<36 - 1)

func lane4Cell(p, c int) uint64 { return 1 << ((p+1)*6 + c + 1) }

func lane4Paint(rows, cols []int, cells []ps.PlanChannelTarget) uint64 {
	var ink uint64
	for _, p := range rows {
		if p > 0 {
			for c := -1; c <= 4; c++ {
				ink |= lane4Cell(p, c)
			}
		}
	}
	for _, c := range cols {
		if c > 0 {
			for p := -1; p <= 4; p++ {
				ink |= lane4Cell(p, c)
			}
		}
	}
	for _, cell := range cells {
		if cell.PlanID > 0 && cell.ChannelID > 0 {
			ink |= lane4Cell(cell.PlanID, cell.ChannelID)
		}
	}
	return ink
}

func TestPropertyLane4ScopeMatrix(t *testing.T) {
	var overlap, globalHole, zeroPlan, cellOnly, allDirty int
	for seed := uint64(1); seed <= 8; seed++ {
		r := rand.New(rand.NewPCG(seed, 403))
		ids := func() []int {
			v := make([]int, r.IntN(7))
			for j := range v {
				v[j] = r.IntN(6) - 1
			}
			return v
		}
		pairs := func() []ps.PlanChannelTarget {
			v := make([]ps.PlanChannelTarget, r.IntN(6))
			for j := range v {
				v[j] = ps.PlanChannelTarget{PlanID: r.IntN(6) - 1, ChannelID: r.IntN(6) - 1}
			}
			return v
		}
		for i := 0; i < 128; i++ {
			// Carry the chosen mode's mathematical base along with its spelling.
			modes := []string{" Global ", "CUSTOM", "channels", "off", "", "unknown"}
			mode := r.IntN(len(modes))
			s := ps.Scope{PlanIDs: ids(), ChannelIDs: ids(), PlanChannels: pairs(),
				ExcludePlanIDs: ids(), ExcludeChannelIDs: ids(), ExcludePlanChannels: pairs()}
			cell := ps.PlanChannelTarget{PlanID: 1 + r.IntN(4), ChannelID: 1 + r.IntN(4)}
			switch i % 10 {
			case 0:
				mode = 2
				s.PlanChannels = append(s.PlanChannels, cell)
				s.ExcludePlanChannels = append(s.ExcludePlanChannels, cell)
			case 1:
				mode, s = 0, ps.Scope{ExcludePlanChannels: []ps.PlanChannelTarget{cell}}
			case 2:
				mode, s = 1, ps.Scope{ChannelIDs: []int{cell.ChannelID}}
			case 3:
				mode, s = 2, ps.Scope{PlanChannels: []ps.PlanChannelTarget{cell}}
			case 4:
				mode, s = 2, ps.Scope{PlanIDs: []int{0, -1}, PlanChannels: []ps.PlanChannelTarget{{PlanID: 1}}}
			}
			s.Scope = modes[mode]
			inc := lane4Paint(s.PlanIDs, s.ChannelIDs, s.PlanChannels)
			exc := lane4Paint(s.ExcludePlanIDs, s.ExcludeChannelIDs, s.ExcludePlanChannels)
			var base uint64
			switch mode {
			case 0:
				base = lane4Grid
			case 1, 2:
				base = inc
			}
			want := base &^ exc
			check := func(label string, form ps.Scope, bits uint64) {
				t.Helper()
				for p := -1; p <= 4; p++ {
					for c := -1; c <= 4; c++ {
						if got := form.Allows(p, c); got != (bits&lane4Cell(p, c) != 0) {
							t.Fatalf("seed=%d case=%d %s at (%d,%d): got %v", seed, i, label, p, c, got)
						}
					}
				}
			}
			check("raw", s, want)
			norm := s
			err := norm.Normalize()
			wantErr := mode > 3 || ((mode == 1 || mode == 2) && inc == 0)
			if (err != nil) != wantErr {
				t.Fatalf("seed=%d case=%d normalize err=%v wantErr=%v", seed, i, err, wantErr)
			}
			if err == nil {
				check("normalized", norm, want)
			}
			dirtyIDs := func(in []int) []int {
				out := append(slices.Clone(in), in...)
				r.Shuffle(len(out), func(a, b int) { out[a], out[b] = out[b], out[a] })
				return append(out, -2, 0)
			}
			dirtyPairs := func(in []ps.PlanChannelTarget) []ps.PlanChannelTarget {
				out := append(slices.Clone(in), in...)
				r.Shuffle(len(out), func(a, b int) { out[a], out[b] = out[b], out[a] })
				return append(out, ps.PlanChannelTarget{PlanID: 1}, ps.PlanChannelTarget{ChannelID: 2})
			}
			dirty := s
			dirty.PlanIDs, dirty.ChannelIDs = dirtyIDs(s.PlanIDs), dirtyIDs(s.ChannelIDs)
			dirty.ExcludePlanIDs, dirty.ExcludeChannelIDs = dirtyIDs(s.ExcludePlanIDs), dirtyIDs(s.ExcludeChannelIDs)
			dirty.PlanChannels, dirty.ExcludePlanChannels = dirtyPairs(s.PlanChannels), dirtyPairs(s.ExcludePlanChannels)
			check("append junk, duplicate and permute", dirty, want)
			tight := s
			tight.ExcludePlanChannels = append(slices.Clone(s.ExcludePlanChannels), cell)
			check("append exclusion", tight, want&^lane4Cell(cell.PlanID, cell.ChannelID))
			noInc := s
			noInc.PlanIDs, noInc.ChannelIDs, noInc.PlanChannels = nil, nil, nil
			afterRemoval := uint64(0)
			if mode == 0 {
				afterRemoval = want
			}
			check("remove includes", noInc, afterRemoval)
			bad := s
			bad.Scope = "broken"
			check("unknown mode", bad, 0)
			switch i % 10 {
			case 0:
				if inc&exc&lane4Cell(cell.PlanID, cell.ChannelID) != 0 && !s.Allows(cell.PlanID, cell.ChannelID) {
					overlap++
				}
			case 1:
				if !s.Allows(cell.PlanID, cell.ChannelID) && s.Allows(0, 0) {
					globalHole++
				}
			case 2:
				if s.Allows(0, cell.ChannelID) {
					zeroPlan++
				}
			case 3:
				if inc == lane4Cell(cell.PlanID, cell.ChannelID) && s.Allows(cell.PlanID, cell.ChannelID) {
					cellOnly++
				}
			case 4:
				if inc == 0 && err != nil {
					allDirty++
				}
			}
		}
	}
	if overlap*globalHole*zeroPlan*cellOnly*allDirty == 0 {
		t.Fatalf("missing witness: overlap=%d global=%d zero=%d cell=%d dirty=%d", overlap, globalHole, zeroPlan, cellOnly, allDirty)
	}
}
