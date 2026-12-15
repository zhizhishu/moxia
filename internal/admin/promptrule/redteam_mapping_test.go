package promptrule

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 预览只做一次渠道映射：精确键优先、折叠兜底（带输入 trim 与最小键定案）、右值为空算未命中、不追第二跳。
func TestRedTeamUpstreamModelResolvesOneMappingHop(t *testing.T) {
	channel := model.Channel{ModelMapping: map[string]string{
		"a": "b", "b": "c", "x": "y", "y": "x",
		"fold-case": "up-fold", "UP-EXACT": "up-folded", "up-exact": "up-exact-value",
		"blank-target": "   ", "BLANK-TARGET": "nonempty", "Fold-X": "up-upper", "fold-x": "up-lower",
	}}
	cases := []struct{ request, want string }{
		{"a", "b"},
		{"b", "c"},
		{"x", "y"},
		{"fold-case", "up-fold"},
		{"Fold-Case", "up-fold"},
		{"  Fold-Case  ", "up-fold"},
		{"up-exact", "up-exact-value"},
		{"blank-target", "blank-target"},
		{"undeclared", "undeclared"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := redTeamUpstreamModel(channel, tc.request); got != tc.want {
			t.Errorf("redTeamUpstreamModel(%q) = %q, want %q", tc.request, got, tc.want)
		}
	}
	// 两个键折叠后同名时按最小键定案，重复调用不得摇摆。
	for i := 0; i < 8; i++ {
		if got := redTeamUpstreamModel(channel, "FOLD-X"); got != "up-upper" {
			t.Fatalf("folded tie-break is not deterministic: got %q, want the smallest key's value", got)
		}
	}
	if got := redTeamUpstreamModel(model.Channel{}, "a"); got != "a" {
		t.Fatalf("empty mapping = %q, want the request name unchanged", got)
	}
}
