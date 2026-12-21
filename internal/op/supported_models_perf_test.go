package op

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Frozen pre-optimization list, matcher and alias intersection; do not delegate
// the reference to the candidate implementation.
func refSupportedModelsList(value string) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0)
	for _, part := range strings.Split(value, ",") {
		name := dbmodel.CleanOneMillionCapabilityModelName(part)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		models = append(models, name)
	}
	return models
}

func refIsModelSupported(supportedModels string, modelName string) bool {
	modelName = strings.TrimSpace(modelName)
	if strings.TrimSpace(supportedModels) == "" {
		return true
	}
	if modelName == "" {
		return false
	}
	for _, allowed := range refSupportedModelsList(supportedModels) {
		if refSupportedModelMatches(allowed, modelName) {
			return true
		}
	}
	return false
}

func refSupportedModelMatches(allowed string, requested string) bool {
	allowed = strings.TrimSpace(allowed)
	requested = dbmodel.CleanOneMillionCapabilityModelName(requested)
	allowed = dbmodel.CleanOneMillionCapabilityModelName(allowed)
	if strings.EqualFold(allowed, requested) {
		return true
	}

	return refModelAliasIntersects(refModelSupportAliases(allowed), refModelSupportAliases(requested))
}

func refModelSupportAliases(modelName string) []string {
	seen := make(map[string]struct{})
	aliases := make([]string, 0, 4)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		aliases = append(aliases, value)
	}

	add(modelName)
	add(transformermodel.NormalizeAnthropicModelAlias(modelName))
	for _, candidate := range transformermodel.AnthropicModelAliasCandidates(modelName) {
		add(candidate)
	}
	return aliases
}

func refModelAliasIntersects(left []string, right []string) bool {
	for _, l := range left {
		for _, r := range right {
			if strings.EqualFold(l, r) {
				return true
			}
		}
	}
	return false
}

func TestSupportedModelsHotMatchesReference(t *testing.T) {
	for _, tc := range []struct {
		csv, query string
		want       bool
	}{
		{" ", "", true}, {", ,", "m", false}, {"m", " ", false},
		{"K", "K", true}, {"S", "ſ", true}, {"x[1m][1M]", "X", true},
		{"\u2003x\u00a0", "x", true},
	} {
		if got := IsModelSupported(tc.csv, tc.query); got != tc.want || refIsModelSupported(tc.csv, tc.query) != tc.want {
			t.Fatalf("csv=%q query=%q got=%v want=%v", tc.csv, tc.query, got, tc.want)
		}
	}
	rng := rand.New(rand.NewSource(61301))
	names := []string{"", " ", "K", "K", "S", "ſ", "a", "A", "[1m]", "m[1M][1m]",
		"opus", "opus[1m]", "claude-opus-4-7", "claude-opus-4.8", "haiku",
		"claude-haiku-4-5", "fable", "claude-fable-5", "sonnet", "模型", "other"}
	for i := 0; i < 2000; i++ {
		list := make([]string, rng.Intn(24))
		for j := range list {
			list[j] = names[rng.Intn(len(names))]
			if rng.Intn(4) == 0 {
				list[j] = "\u2003" + list[j] + "\t"
			}
		}
		csv, query := strings.Join(list, ","), names[rng.Intn(len(names))]
		if got, want := IsModelSupported(csv, query), refIsModelSupported(csv, query); got != want {
			t.Fatalf("case=%d csv=%q query=%q got=%v want=%v", i, csv, query, got, want)
		}
	}
	csv := strings.Repeat("dup,", 2048)
	if IsModelSupported(csv, "missing") != refIsModelSupported(csv, "missing") {
		t.Fatal("duplicate-only miss")
	}
}

var supportedHotSink bool

func BenchmarkSupportedModelsHot(b *testing.B) {
	for _, n := range []int{1, 8, 64, 512} {
		names := make([]string, n)
		for j := range names {
			names[j] = fmt.Sprintf("local-%04d", j)
		}
		csv := strings.Join(names, ",")
		aliasList := append([]string(nil), names...)
		aliasList[n-1] = "claude-opus-4-8"
		for _, tc := range []struct{ name, raw, query string }{
			{"First", csv, names[0]}, {"Middle", csv, names[n/2]}, {"Last", csv, names[n-1]},
			{"Miss", csv, "missing"}, {"AliasOnly", strings.Join(aliasList, ","), "opus"},
			{"DuplicateMiss", strings.Repeat("dup,", n), "missing"},
		} {
			for _, impl := range []struct {
				name string
				fn   func(string, string) bool
			}{{"Ref", refIsModelSupported}, {"New", IsModelSupported}} {
				b.Run(fmt.Sprintf("N%d/%s/%s", n, tc.name, impl.name), func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						supportedHotSink = impl.fn(tc.raw, tc.query)
					}
				})
			}
		}
	}
}
