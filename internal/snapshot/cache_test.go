package snapshot

import (
	"sync"
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
)

func TestCacheZeroValueAndMutations(t *testing.T) {
	var c Cache[int, int]
	if _, ok := c.Get(1); ok || c.Len() != 0 {
		t.Fatal("zero cache must be empty")
	}
	c.Set(1, 10)
	v, ok := c.Update(1, func(v int, exists bool) (int, bool) {
		if !exists {
			t.Fatal("update lost existing value")
		}
		return v + 1, true
	})
	if !ok || v != 11 {
		t.Fatalf("update = %d, %v", v, ok)
	}
	input := map[int]int{2: 20, 3: 30}
	c.ReplaceAll(input)
	input[2] = 99
	out := c.GetAll()
	out[2] = 88
	if v, ok := c.Get(2); !ok || v != 20 {
		t.Fatalf("snapshot mutated: %d %v", v, ok)
	}
	if c.Exists(1) || !c.Exists(2, 3) {
		t.Fatal("replace/exists mismatch")
	}
	if c.Del(2, 2, 9) != 1 {
		t.Fatal("delete count")
	}
	if _, ok := c.Update(3, func(int, bool) (int, bool) { return 0, false }); ok {
		t.Fatal("update delete retained row")
	}
	c.Clear()
	if c.Len() != 0 {
		t.Fatal("clear retained rows")
	}
}

func TestChannelAndProfileSnapshotsDoNotAlias(t *testing.T) {
	text := "original"
	channel := model.Channel{
		ID: 1, BaseUrls: []model.BaseUrl{{URL: "https://original"}},
		Keys:             []model.ChannelKey{{ChannelKey: "original"}},
		DiscoveredModels: []string{"original"}, SelectedModels: []string{},
		ModelMapping: map[string]string{"a": "original"},
		CustomHeader: []model.CustomHeader{{HeaderValue: "original"}},
		Capabilities: []string{"original"}, ParamOverride: &text,
		ChannelProxy: &text, MatchRegex: &text,
		Stats:      &model.StatsChannel{ChannelID: 1},
		BatchImage: &model.ChannelBatchImage{Models: []string{"original"}},
	}
	c := NewCache[int, model.Channel](cloneChannel)
	c.Set(1, channel)
	channel.Keys[0].ChannelKey = "input mutation"
	text = "input mutation"
	mutate := func(v *model.Channel) {
		v.BaseUrls[0].URL = "changed"
		v.Keys[0].ChannelKey = "changed"
		v.DiscoveredModels[0] = "changed"
		v.ModelMapping["a"] = "changed"
		v.CustomHeader[0].HeaderValue = "changed"
		v.Capabilities[0] = "changed"
		*v.ParamOverride = "changed"
		*v.ChannelProxy = "changed"
		*v.MatchRegex = "changed"
		v.Stats.ChannelID = 2
		v.BatchImage.Models[0] = "changed"
	}
	v, _ := c.Get(1)
	mutate(&v)
	all := c.GetAll()
	v = all[1]
	mutate(&v)
	v, _ = c.Get(1)
	if v.BaseUrls[0].URL != "https://original" || v.Keys[0].ChannelKey != "original" ||
		v.DiscoveredModels[0] != "original" || v.ModelMapping["a"] != "original" ||
		v.CustomHeader[0].HeaderValue != "original" || v.Capabilities[0] != "original" ||
		*v.ParamOverride != "original" || *v.ChannelProxy != "original" || *v.MatchRegex != "original" ||
		v.Stats.ChannelID != 1 || v.BatchImage.Models[0] != "original" || v.SelectedModels == nil {
		t.Fatalf("channel snapshot aliased or changed empty slice: %+v", v)
	}
	flag := true
	p := NewCache[int, model.FingerprintProfile](cloneProfile)
	p.Set(1, model.FingerprintProfile{ClaudeStabilize: &flag})
	flag = false
	profile, _ := p.Get(1)
	if !*profile.ClaudeStabilize {
		t.Fatal("profile input aliased")
	}
	*profile.ClaudeStabilize = false
	profile, _ = p.Get(1)
	if !*profile.ClaudeStabilize {
		t.Fatal("profile output aliased")
	}
}

func TestConcurrentCacheUpdatesDoNotLoseWrites(t *testing.T) {
	var c Cache[int, int]
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				c.Update(1, func(v int, _ bool) (int, bool) { return v + 1, true })
				c.Get(1)
			}
		}()
	}
	wg.Wait()
	if v, _ := c.Get(1); v != 800 {
		t.Fatalf("lost writes: %d", v)
	}
}
