package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestRelayLogQueueOverloadMarkerSurvivesClear(t *testing.T) {
	ctx := setupRelayLogTest(t)
	resetRelayLogQueueForTest(t)
	t.Cleanup(func() {
		select {
		case <-relayLogFlushSignal:
		default:
		}
	})
	if err := SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < relayLogPendingMaxSize+1; i++ {
		relayLogAddPending(model.RelayLog{ID: int64(9300 + i), Time: 1, UserID: 1})
	}
	health, err := RelayLogQueueHealthGet()
	if err != nil || health.DroppedTotal < 1 || health.PendingCount != relayLogPendingMaxSize {
		t.Fatalf("overload marker missing: health=%+v err=%v", health, err)
	}
	if err := RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	health, err = RelayLogQueueHealthGet()
	if err != nil || health.PendingCount != 0 || health.DroppedTotal < 1 {
		t.Fatalf("clear lost the pending drain or the cumulative overload marker: health=%+v err=%v", health, err)
	}
}
