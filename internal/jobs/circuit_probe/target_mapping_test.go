package circuit_probe

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// ServesModel 只对选中模型名查一次表：折叠命中的请求别名不是上游名；已决上游名
// 与映射右值集合按上游名接受，右值集合不再递归查表。
func TestServesModelResolvesSelectedNamesOneHop(t *testing.T) {
	folded := model.Channel{
		SelectedModels: []string{"alias-a"},
		ModelMapping:   map[string]string{"ALIAS-A": "up-b"},
	}
	if ServesModel(folded, "alias-a") {
		t.Fatal("a selected mapping key (case-folded) is a request alias, not an upstream name")
	}
	if !ServesModel(folded, "up-b") {
		t.Fatal("the single-hop target of a selected alias must validate")
	}
	chain := model.Channel{
		SelectedModels: []string{"alias-a"},
		ModelMapping:   map[string]string{"alias-a": "up-b", "up-b": "up-c"},
	}
	if !ServesModel(chain, "up-b") {
		t.Fatal("a known upstream name must validate without being remapped to its successor")
	}
	if !ServesModel(chain, "up-c") {
		t.Fatal("mapping targets validate as upstream names even when they are mapping keys")
	}
	direct := model.Channel{SelectedModels: []string{"up-b"}}
	if !ServesModel(direct, "UP-B") {
		t.Fatal("a selected upstream name still compares case-insensitively")
	}
	if ServesModel(direct, "other-model") {
		t.Fatal("an unrelated upstream name must not validate")
	}
}
