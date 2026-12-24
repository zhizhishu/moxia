package snapshot

import (
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestOperatorLogTextIsExactAndNonDestructive(t *testing.T) {
	const id = -92173
	const key = "operator-fixture"
	const user = "sk-FIXTURE-USER-012345 AKIAABCDEFGHIJKLMNOP Bearer synthetic-user"
	Channels.Set(id, model.Channel{
		Keys:         []model.ChannelKey{{ChannelKey: key}},
		CustomHeader: []model.CustomHeader{{HeaderKey: "Authorization", HeaderValue: "Bearer only-for-upstream"}},
	})
	t.Cleanup(func() { Channels.Del(id) })
	raw := `{ "same": 9007199254740993, "same":"` + user + `", "a":"operator-\u0066ixture / only-for-upstream" }`
	want := strings.Replace(raw, `operator-\u0066ixture / only-for-upstream`, "[已省略] / [已省略]", 1)
	if got := OperatorLogText(raw); got != want {
		t.Fatal("operator echo must disappear without rewriting other JSON text")
	}
	if got := OperatorLogText(user); got != user {
		t.Fatal("user text was masked by shape")
	}
	Channels.Set(id, model.Channel{Keys: []model.ChannelKey{{ChannelKey: "new-operator-fixture-only"}}})
	if OperatorLogText("new-operator-fixture-only") != "[已省略]" {
		t.Fatal("replaced snapshot not observed")
	}
}
