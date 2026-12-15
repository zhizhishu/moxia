package batchimage

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// upstreamModelFor 是批图选渠唯一的查表点：一跳，不把结果再查一次；折叠兜底带输入 trim 与最小键定案。
func TestUpstreamModelForResolvesOneMappingHop(t *testing.T) {
	channel := &model.Channel{ModelMapping: map[string]string{
		"a": "b", "b": "c", "x": "y", "y": "x",
		"fold-case": "up-fold", "UP-EXACT": "up-folded", "up-exact": "up-exact-value",
		"blank-target": "   ", "BLANK-TARGET": "nonempty", "Fold-X": "up-upper", "fold-x": "up-lower",
		"padded-target": " up-padded ",
	}}
	cases := []struct{ name, want string }{
		{"a", "b"},
		{"b", "c"},
		{"x", "y"},
		{"fold-case", "up-fold"},
		{"Fold-Case", "up-fold"},
		{"  Fold-Case  ", "up-fold"},
		{"up-exact", "up-exact-value"},
		{"blank-target", "blank-target"},
		{"padded-target", "up-padded"},
		{"undeclared", "undeclared"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := upstreamModelFor(channel, tc.name); got != tc.want {
			t.Errorf("upstreamModelFor(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	// 两个键折叠后同名时按最小键定案，重复调用不得摇摆。
	for i := 0; i < 8; i++ {
		if got := upstreamModelFor(channel, "FOLD-X"); got != "up-upper" {
			t.Fatalf("folded tie-break is not deterministic: got %q, want the smallest key's value", got)
		}
	}
	if got := upstreamModelFor(&model.Channel{}, "a"); got != "a" {
		t.Fatalf("empty mapping = %q, want the request name unchanged", got)
	}
	if got := upstreamModelFor(nil, "a"); got != "a" {
		t.Fatalf("nil channel = %q, want the request name unchanged", got)
	}
}

// 换查表不改批图的两道既有边界：渠道声明的模型集合、方案授权范围。
func TestBatchImageCandidateKeepsModelAndPlanLimits(t *testing.T) {
	channel := &model.Channel{
		Type:    outbound.OutboundTypeGemini,
		Enabled: true,
		BatchImage: &model.ChannelBatchImage{
			Provider: model.BatchImageProviderGeminiAPI,
			Models:   []string{"up-a"},
		},
		ModelMapping: map[string]string{"alias-a": "up-a"},
	}
	if batchImageChannelCandidate(channel, "alias-a", PlanScope{}) {
		t.Fatal("a mapping must not push an undeclared request name through the batch model gate")
	}
	if !batchImageChannelCandidate(channel, "up-a", PlanScope{}) {
		t.Fatal("the declared model must still qualify without a plan context")
	}
	denied := PlanScope{mode: planScopeChannels, channels: map[int]struct{}{}}
	if batchImageChannelCandidate(channel, "up-a", denied) {
		t.Fatal("an enforced empty plan scope must still deny the channel")
	}
}
