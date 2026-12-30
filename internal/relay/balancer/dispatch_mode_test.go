package balancer

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestAttemptDispatchEvidenceDoesNotAlterCounting(t *testing.T) {
	it := &Iterator{candidates: []model.GroupItem{{}}, stickyIdx: -1}
	it.StartAttempt(1, 2, "one").End(model.AttemptFailed, 503, "failed")
	it.StartRaceAttempt(2, 3, "two").End(model.AttemptFailed, 0, model.AttemptMsgRacedOut)
	it.StartRaceAttempt(3, 4, "three").End(model.AttemptSuccess, 200, "")
	encoded, err := json.Marshal(it.Attempts())
	if err != nil {
		t.Fatal(err)
	}
	var a []model.ChannelAttempt
	if err := json.Unmarshal(encoded, &a); err != nil {
		t.Fatal(err)
	}
	if len(a) != 3 || a[0].DispatchMode != "serial" || a[1].DispatchMode != "race" || a[2].DispatchMode != "race" || a[2].HTTPStatus != 200 {
		t.Fatalf("attempts: %s", encoded)
	}
	if !model.RelayLogCountedChannelAttempt(a[0]) || model.RelayLogCountedChannelAttempt(a[1]) || !model.RelayLogCountedChannelAttempt(a[2]) {
		t.Fatal("dispatch evidence changed the chargeable attempt boundary")
	}
	var legacy model.ChannelAttempt
	if err := json.Unmarshal([]byte(`{"status":"failed"}`), &legacy); err != nil || legacy.DispatchMode != "" {
		t.Fatal("legacy mode must remain unknown")
	}
}
