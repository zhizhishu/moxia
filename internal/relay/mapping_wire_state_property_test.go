package relay

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

type lane4Edge struct{ from, to string }

// Rank candidate edges rather than searching a map and refining a running best.
func lane4EdgeOracle(edges []lane4Edge, query string) (string, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", false
	}
	type ranked struct {
		lane4Edge
		key  string
		rank int
	}
	var matches []ranked
	for _, e := range edges {
		key := strings.TrimSpace(e.from)
		if !strings.EqualFold(key, q) {
			continue
		}
		rank := 2
		switch {
		case e.from == q:
			rank = 0
		case key == q:
			rank = 1
		}
		matches = append(matches, ranked{e, key, rank})
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.key != b.key {
			return a.key < b.key
		}
		return a.from < b.from
	})
	if len(matches) == 0 {
		return "", false
	}
	value := strings.TrimSpace(matches[0].to)
	return value, value != ""
}

func TestPropertyLane4MappingWire(t *testing.T) {
	var chain, resolved, exactEmpty int
	for seed := uint64(1); seed <= 8; seed++ {
		r := rand.New(rand.NewPCG(seed, 401))
		for i := 0; i < 128; i++ {
			suffix := fmt.Sprintf("%d", r.Uint64())
			prefix := ""
			if i%2 == 0 {
				prefix = "provider/"
			}
			a, b, c := prefix+"A"+suffix, prefix+"B"+suffix, prefix+"C"+suffix
			edges := []lane4Edge{{a, b}, {b, c}, {c, c}}
			for n := range r.IntN(6) {
				edges = append(edges, lane4Edge{fmt.Sprintf("extra-%d", n), a})
			}
			query := a
			switch i % 8 {
			case 1:
				edges[1].to = a // a two-node cycle
			case 2:
				edges[0].to = "  "
				edges = append(edges, lane4Edge{strings.ToLower(a), b})
			case 3:
				edges[0].from = "　" + a
				edges = append(edges, lane4Edge{a + " ", c}, lane4Edge{strings.ToLower(a), a})
				query = a + "　"
			case 4:
				query = "　" + strings.ToLower(a) + "　"
			case 5:
				query = " unknown "
			case 6:
				edges = nil
			case 7:
				query = c
			}

			want, hit := lane4EdgeOracle(edges, query)
			for perm := 0; perm < 2; perm++ {
				r.Shuffle(len(edges), func(i, j int) { edges[i], edges[j] = edges[j], edges[i] })
				m := map[string]string{}
				for _, e := range edges {
					m[e.from] = e.to
				}
				snapshot := maps.Clone(m)
				got, ok := dbmodel.ModelMappingLookup(m, query)
				if got != want || ok != hit {
					t.Fatalf("seed=%d case=%d perm=%d lookup=(%q,%v) want=(%q,%v)", seed, i, perm, got, ok, want, hit)
				}
				ch := &dbmodel.Channel{ModelMapping: m}
				wire := query
				if hit {
					wire = want
				}
				if actual := wireModelForItem(ch, dbmodel.GroupItem{ModelName: query}); actual != wire {
					t.Fatalf("seed=%d case=%d first hop=%q want %q", seed, i, actual, wire)
				}
				for _, name := range []string{wire, query} {
					if actual := wireModelForItem(ch, dbmodel.GroupItem{ModelName: name, UpstreamResolved: true}); actual != name {
						t.Fatalf("seed=%d case=%d resolved name changed", seed, i)
					}
				}
				if !maps.Equal(m, snapshot) {
					t.Fatalf("seed=%d case=%d input map mutated", seed, i)
				}
				if i%8 == 0 && wire == b {
					if second, ok := dbmodel.ModelMappingLookup(m, wire); ok && second == c {
						chain++
						if wireModelForItem(ch, dbmodel.GroupItem{ModelName: wire, UpstreamResolved: true}) == b {
							resolved++
						}
					}
				}
				if i%8 == 2 && !ok && wire == a && m[strings.ToLower(a)] == b {
					exactEmpty++
				}
			}
		}
	}
	if chain == 0 || resolved == 0 || exactEmpty == 0 {
		t.Fatalf("missing witnesses chain=%d resolved=%d exactEmpty=%d", chain, resolved, exactEmpty)
	}
}
