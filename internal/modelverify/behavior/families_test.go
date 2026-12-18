package behavior

import (
	"reflect"
	"testing"
)

// 新一代型号在家族表里的识别。家族表是指纹判定与 relay 家族比对的共同入口，
// 认不出家族时两侧都只能沉默（"无法比较"），所以这批型号必须认得出。
func TestInferFamiliesNewModelFamilies(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		// 参考库里已有、但 alias 表此前没有的两家。
		{"ergo-1.0", []string{"ergo"}},
		{"minimax-m4", []string{"minimax"}},
		{"qwen4-35b-a3b", []string{"qwen"}},
		{"step-5", []string{"step"}},
		{"claude-fable-5-2", []string{"anthropic"}},
		{"claude-sonnet-5-5", []string{"anthropic"}},
		{"gpt-6.2-astra", []string{"openai"}},
		{"gpt-6.2-sol", []string{"openai"}},
		// 渠道常带厂商标识，识别不能因为前缀而失效。
		{"amazon/ergo-1.0", []string{"ergo"}},
		{"stepfun/step-5", []string{"step"}},
		{"openai/gpt-6.2-sol", []string{"openai"}},
		{"Anthropic/Claude-Sonnet-5-5", []string{"anthropic"}},
	} {
		if got := InferFamilies(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.text, got, tc.want)
		}
	}
}

// 新加的两个家族走边界匹配（"step"/"ergo" 都是普通英文词），旧家族仍是裸子串。
// 这条钉死"没有把整张表一起收紧"——收紧既有家族会让 gpt-5.5-turbo 这类型号漏掉。
// "xaix" 是 xai 的真实反例（"taxation" 根本不含 xai，不能拿来当例子）。
func TestInferFamiliesBoundaryOnlyForRegisteredFamilies(t *testing.T) {
	for _, text := range []string{"steps-1", "sidestep-2", "ergonomic-mouse", "xaix", "myxaiword"} {
		if got := InferFamilies(text); len(got) != 0 {
			t.Errorf("%q: 词内片段不该命中家族，实际 %v", text, got)
		}
	}
	// 旧家族保持裸子串语义：连字符型号照样命中。
	if got := InferFamilies("gpt-5.5-turbo"); !reflect.DeepEqual(got, []string{"openai"}) {
		t.Errorf("gpt-5.5-turbo: got %v, want [openai]", got)
	}
	if got := InferFamilies("claude-fable-5-2-mini"); !reflect.DeepEqual(got, []string{"anthropic"}) {
		t.Errorf("claude-fable-5-2-mini: got %v, want [anthropic]", got)
	}
}

// 家族表本身不许出现"两家长度相同的别名互相顶掉"这种笔误：新增家族名必须能
// 被自身别名命中，且不得把别的家族一并带出来。
func TestInferFamiliesNewFamiliesAreSelfConsistent(t *testing.T) {
	for _, tc := range []struct{ model, family string }{
		{"ergo-1.0", "ergo"},
		{"step-5", "step"},
	} {
		if _, ok := familyAliases[tc.family]; !ok {
			t.Fatalf("家族 %q 缺失", tc.family)
		}
		if _, ok := boundaryAliasFamilies[tc.family]; !ok {
			t.Fatalf("家族 %q 必须登记为边界匹配（别名是普通英文词）", tc.family)
		}
		got := InferFamilies(tc.model)
		if len(got) != 1 || got[0] != tc.family {
			t.Fatalf("%q: got %v, want [%s]", tc.model, got, tc.family)
		}
	}
}

func TestMuseBoundary(t *testing.T) {
	for _, name := range []string{"Muse", "acme/muse-ember-1.1", "MUSE-EMBER-1.1"} {
		if !FamiliesIntersect(InferFamilies(name), []string{"muse"}) {
			t.Errorf("missed %s", name)
		}
	}
	for _, name := range []string{"amusement", "museum", "amuse-ember"} {
		if FamiliesIntersect(InferFamilies(name), []string{"muse"}) {
			t.Errorf("false hit %s", name)
		}
	}
}
