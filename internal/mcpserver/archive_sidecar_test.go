package mcpserver_test

import (
	"context"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestMCPToolCallMainLogNotInDroppableAttachmentQueue(t *testing.T) {
	e := setup(t)
	set(t, model.SettingKeyRelayLogKeepEnabled, "true")
	set(t, model.SettingKeyArchiveAsyncEnabled, "true")
	t.Cleanup(func() { _ = op.SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false") })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = logimage.WaitAttachmentIdle(ctx)
	cancel()
	logimage.ResetAttachmentStatsForTest()
	resume := logimage.PauseAttachmentWorkerForTest()
	t.Cleanup(func() {
		resume()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = logimage.WaitAttachmentIdle(ctx)
		cancel()
	})
	for i := 0; i < logimage.AttachmentSlots; i++ {
		if ok, reason := logimage.SubmitAttachment(pngBase64, false, nil); !ok {
			t.Fatalf("fill %d: %s", i, reason)
		}
	}
	beforeDrops := logimage.AttachmentStatsSnapshot().DroppedTotal
	beforeRows := len(logs(t))
	session := connect(t, e, e.keys[0], false)
	result := mustCallTool(t, session, nil, "list_image_models")
	if result.IsError {
		t.Fatalf("list_image_models failed while attachment queue full: %+v", result)
	}
	rows := logs(t)[beforeRows:]
	if len(rows) != 1 || rows[0].RequestSource == nil || *rows[0].RequestSource != "mcp" {
		t.Fatalf("tools/call main log rows = %+v", rows)
	}
	if afterDrops := logimage.AttachmentStatsSnapshot().DroppedTotal; afterDrops != beforeDrops {
		t.Fatalf("MCP main log touched attachment queue: drop %d -> %d", beforeDrops, afterDrops)
	}
	view, err := op.RelayLogAttachmentList(context.Background(), rows[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Saved)+len(view.Pending)+len(view.Omitted)+len(view.Unavailable) != 0 {
		t.Fatalf("MCP main log entered attachment sidecar: %+v", view)
	}
}
