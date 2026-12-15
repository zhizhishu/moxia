package model

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestModelMappingLookupOneHop(t *testing.T) {
	for _, tc := range []struct {
		mapping map[string]string
		name    string
		want    string
	}{
		{nil, "A", ""},
		{map[string]string{"": "B"}, " ", ""},
		{map[string]string{"A": " B ", "B": "C"}, " a ", "B"},
		{map[string]string{"A": "B", "B": "C"}, "B", "C"},
		{map[string]string{"A": "B", "B": "A"}, "A", "B"},
		{map[string]string{"A": "B", "a": " "}, "a", ""},
		{map[string]string{" A ": "first", "A": "second"}, " A ", "second"},
		{map[string]string{" A ": "first", "a": "second"}, " A ", "first"},
		{map[string]string{"A ": "first", " A": "second"}, "a", "second"},
		{map[string]string{"AB": "first", "Ab": "second", "ab": "third"}, "aB", "first"},
		{map[string]string{"model": "Base"}, "vendor/model", ""},
		{map[string]string{"model": "Base"}, "model[1m]", ""},
	} {
		for range 32 {
			got, ok := ModelMappingLookup(tc.mapping, tc.name)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("lookup(%v, %q) = %q,%v; want %q", tc.mapping, tc.name, got, ok, tc.want)
			}
		}
	}
	for range 32 {
		got := NormalizeModelMapping(map[string]string{" A ": "x", "A": " y ", "a": "z", " b": "p", "b ": "q"})
		if !reflect.DeepEqual(got, map[string]string{"A": "y", "a": "z", "b": "p"}) {
			t.Fatalf("unstable normalization: %v", got)
		}
	}
	if NormalizeModelMapping(nil) != nil || NormalizeModelMapping(map[string]string{}) == nil {
		t.Fatal("lost nil/empty distinction")
	}
}

func TestChannelHiddenOriginalModelSet(t *testing.T) {
	ch := Channel{
		Model:            "B,C",
		CustomModel:      "opus[1m]",
		DiscoveredModels: []string{"D"},
		ModelMapping: map[string]string{
			"A": "b[1M]", "A2": "B", "B": "C", "c": "C", "x": "D",
			"large": "opus[1m]", "empty": " ",
		},
	}
	if got := ChannelHiddenOriginalModelSet(nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := NormalizeModelMappingAliasOnly(nil, nil); got == nil || len(got) != 0 {
		t.Fatal("expected an empty JSON array")
	}
	ch.ModelMappingAliasOnly = []string{" A ", "A", "a", "A2", "c", "missing", "empty", "x", "large"}
	if got := NormalizeModelMappingAliasOnly(ch.ModelMappingAliasOnly, ch.ModelMapping); !reflect.DeepEqual(got, []string{"A", "A2", "c", "x", "large"}) {
		t.Fatal(got)
	}
	want := map[string]struct{}{"b": {}, "claude-opus-4-8": {}}
	if got := ChannelHiddenOriginalModelSet(&ch); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	delete(ch.ModelMapping, "A")
	if got := ChannelHiddenOriginalModelSet(&ch); !reflect.DeepEqual(got, want) {
		t.Fatal("second alias must keep hiding B", got)
	}
	ch.ModelMapping["A2"] = "C"
	if got := ChannelHiddenOriginalModelSet(&ch); !reflect.DeepEqual(got, map[string]struct{}{"c": {}, "claude-opus-4-8": {}}) {
		t.Fatal(got)
	}
	ch.SelectedModels = []string{"B"}
	if got := ChannelHiddenOriginalModelSet(&ch); len(got) != 0 {
		t.Fatal("CSV must not override selection", got)
	}
	var req ChannelUpdateRequest
	if err := json.Unmarshal([]byte(`{"model_mapping_alias_only":[]}`), &req); err != nil || req.ModelMappingAliasOnly == nil {
		t.Fatal("explicit [] lost", err)
	}
	if err := json.Unmarshal([]byte(`{"model_mapping_alias_only":null}`), &req); err != nil || req.ModelMappingAliasOnly != nil {
		t.Fatal("null must not clear switches", err)
	}
}
