package requestaudit

import (
	"fmt"
	"strings"
	"testing"
)

func benchmarkLocalRules(count int) []Rule {
	rules := make([]Rule, count)
	for i := range rules {
		id := fmt.Sprintf("Token-%04d", i)
		rules[i] = Rule{ID: id, Name: id, Action: ActionWarn, Enabled: true, Literals: []string{id}}
	}
	return rules
}

var (
	benchmarkLocalFindings []Finding
	benchmarkLocalBlocked  bool
	benchmarkLocalPlan     *localMatcher
)

// Same process, CPU, rules and sample for both implementations. The steady-state
// pair times matching only. Snapshot construction is measured independently.
func BenchmarkLocalLiteralScan(b *testing.B) {
	for _, count := range []int{1, 16, 256, 1024} {
		rules := benchmarkLocalRules(count)
		m := compileLocalRules(rules)
		for _, size := range []int{0, 4096, MaxSampleBytes} {
			for _, shape := range []string{"miss", "last-hit", "repeated-hit"} {
				if size == 0 && shape != "miss" {
					continue
				}
				unit := "Synthetic 猫 Ω Field "
				if shape == "repeated-hit" {
					unit = "Token-0000 "
				}
				text := strings.Repeat(unit, size/len(unit)+1)[:size]
				if shape == "last-hit" {
					last := rules[count-1].Literals[0]
					text = text[:size-len(last)] + last
				}
				path := fmt.Sprintf("words=%d/bytes=%d/input=%s/", count, size, shape)
				b.Run(path+"legacy", func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(size))
					for b.Loop() {
						benchmarkLocalFindings, benchmarkLocalBlocked = referenceLocal(rules, text)
					}
				})
				b.Run(path+"compiled", func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(size))
					for b.Loop() {
						benchmarkLocalFindings, benchmarkLocalBlocked = m.find(text)
					}
				})
			}
		}
	}
}

func BenchmarkLocalLiteralRebuild(b *testing.B) {
	for _, count := range []int{1, 16, 256, 1024} {
		rules := benchmarkLocalRules(count)
		b.Run(fmt.Sprintf("words=%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchmarkLocalPlan = compileLocalRules(rules)
			}
		})
	}
}
