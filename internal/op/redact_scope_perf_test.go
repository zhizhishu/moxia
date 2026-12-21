package op

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/policyscope"
)

func keepRedactHotState(tb testing.TB) {
	tb.Helper()
	raw, exists := settingCache.Get(model.SettingKeyRedactScope)
	entry := redactScopeParsed.Load()
	redactScopeWarnMu.Lock()
	warn := redactScopeWarnRaw
	redactScopeWarnMu.Unlock()
	tb.Cleanup(func() {
		if exists {
			settingCache.Set(model.SettingKeyRedactScope, raw)
		} else {
			settingCache.Del(model.SettingKeyRedactScope)
		}
		redactScopeParsed.Store(entry)
		redactScopeWarnMu.Lock()
		redactScopeWarnRaw = warn
		redactScopeWarnMu.Unlock()
	})
}

const (
	redactHotA = `{"scope":"channels","channel_ids":[9,11]}`
	redactHotB = `{"scope":"channels","channel_ids":[9,12]}`
	redactBad  = "{"
)

func TestRedactScopeHotRotation(t *testing.T) {
	keepRedactHotState(t)
	for _, raw := range []string{redactHotA, redactHotB, redactBad, "", redactHotA} {
		settingCache.Set(model.SettingKeyRedactScope, raw)
		for _, legacy := range []bool{true, false} {
			for _, channel := range []int{0, 9, 10, 11, 12} {
				want := legacy
				switch raw {
				case redactHotA:
					want = channel == 9 || channel == 11
				case redactHotB:
					want = channel == 9 || channel == 12
				}
				if got := RedactScopeMatch(3, channel, legacy); got != want {
					t.Fatalf("setting %q, channel %d, legacy %v: got %v want %v", raw, channel, legacy, got, want)
				}
			}
		}
	}
}

func TestRedactScopeConcurrentPublication(t *testing.T) {
	keepRedactHotState(t)
	settingCache.Set(model.SettingKeyRedactScope, redactHotA)
	redactScopeParsed.Store(nil)
	var wg sync.WaitGroup
	start := make(chan struct{})
	// Each raw has a distinct pair of answers, so a mixed raw/index is detectable
	// even if a different writer wins before this reader returns.
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 512; i++ {
				if !RedactScopeMatch(3, 9, true) || RedactScopeMatch(3, 10, false) {
					t.Error("shared allow/deny sentinel changed during publication")
					return
				}
				if e := redactScopeParsed.Load(); e != nil {
					switch e.raw {
					case redactHotA, redactHotB:
						if !e.ok || e.scope.Allows(3, 11) != (e.raw == redactHotA) ||
							e.scope.Allows(3, 12) != (e.raw == redactHotB) {
							t.Error("raw and compiled membership came from different configurations")
							return
						}
					case redactBad:
						if e.ok {
							t.Error("bad raw published as valid")
							return
						}
					default:
						t.Errorf("unexpected cached setting %q", e.raw)
						return
					}
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		values := []string{redactHotA, redactHotB, redactBad, ""}
		for i := 0; i < 512; i++ {
			settingCache.Set(model.SettingKeyRedactScope, values[i%len(values)])
			RedactScopeMatch(3, 9, true)
		}
	}()
	close(start)
	wg.Wait()
}

// Keep the previous single-entry cache and six linear probes for a fair hot
// baseline. In particular, the reference does not decode JSON on every hit.
type refRedactEntry struct {
	raw   string
	scope policyscope.Scope
	ok    bool
}

func refRedactHot(cache *atomic.Pointer[refRedactEntry], p, c int, legacy bool) bool {
	raw, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil || strings.TrimSpace(raw) == "" {
		return legacy
	}
	e := cache.Load()
	if e == nil || e.raw != raw {
		s, err := decodeRedactScope(raw)
		if err != nil {
			warnRedactScopeBadValue(raw, err)
		}
		e = &refRedactEntry{raw, s, err == nil}
		cache.Store(e)
	}
	if !e.ok {
		return legacy
	}
	s := &e.scope
	mode := s.EffectiveMode()
	if mode == policyscope.ScopeOff || (p > 0 && policyscope.ContainsID(s.ExcludePlanIDs, p)) ||
		(c > 0 && policyscope.ContainsID(s.ExcludeChannelIDs, c)) ||
		(p > 0 && c > 0 && policyscope.ContainsPlanChannel(s.ExcludePlanChannels, p, c)) {
		return false
	}
	return mode == policyscope.ScopeGlobal || (c > 0 && policyscope.ContainsID(s.ChannelIDs, c)) ||
		(p > 0 && policyscope.ContainsID(s.PlanIDs, p)) ||
		(p > 0 && c > 0 && policyscope.ContainsPlanChannel(s.PlanChannels, p, c))
}

func redactBenchRaw(n int) string {
	s := policyscope.Scope{Scope: policyscope.ScopeOff}
	for i := 1; i <= n; i++ {
		s.Scope = policyscope.ScopeChannels
		s.PlanIDs = append(s.PlanIDs, i)
		s.ChannelIDs = append(s.ChannelIDs, n+i)
		s.PlanChannels = append(s.PlanChannels, policyscope.PlanChannelTarget{PlanID: 2*n + i, ChannelID: 3*n + i})
		s.ExcludePlanIDs = append(s.ExcludePlanIDs, 4*n+i)
		s.ExcludeChannelIDs = append(s.ExcludeChannelIDs, 5*n+i)
		s.ExcludePlanChannels = append(s.ExcludePlanChannels, policyscope.PlanChannelTarget{PlanID: 6*n + i, ChannelID: 7*n + i})
	}
	out, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(out)
}

var redactHotSink bool

func BenchmarkRedactScopeHot(b *testing.B) {
	keepRedactHotState(b)
	for _, n := range []int{0, 1, 8, 64, 512, 4096} {
		a := redactBenchRaw(n)
		values := [2]string{a, " " + a}
		for _, tc := range []struct {
			name     string
			p, c     int
			interval int
		}{
			{"Early", 4*n + 1, 1, 0}, {"LastExclude", 7 * n, 8 * n, 0},
			{"LastInclude", 3 * n, 4 * n, 0}, {"Miss", 9*n + 1, 9*n + 1, 0},
			{"Change1", 3 * n, 4 * n, 1}, {"Change10", 3 * n, 4 * n, 10}, {"Change1000", 3 * n, 4 * n, 1000},
		} {
			for _, name := range []string{"Ref", "New"} {
				b.Run(fmt.Sprintf("N%d/%s/%s", n, tc.name, name), func(b *testing.B) {
					var cache atomic.Pointer[refRedactEntry]
					fn := RedactScopeMatch
					if name == "Ref" {
						fn = func(p, c int, legacy bool) bool { return refRedactHot(&cache, p, c, legacy) }
					}
					settingCache.Set(model.SettingKeyRedactScope, a)
					fn(tc.p, tc.c, false)
					i, version := 0, 0
					b.ReportAllocs()
					for b.Loop() {
						if tc.interval != 0 && i%tc.interval == 0 {
							version ^= 1
							settingCache.Set(model.SettingKeyRedactScope, values[version])
						}
						redactHotSink = fn(tc.p, tc.c, false)
						i++
					}
				})
			}
		}
	}
}
