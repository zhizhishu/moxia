package relay

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 异步生图的终态落账必须像同步 / 原文路径一样记下这把 Key 的 last_used_at 与
// last_used_ip（op.APIKeyRecordUse），否则异步专用的 Key 在列表里永远显示「从未使用」。
// 用例走真实 sqlite：先断内存缓存，再 flush 批量落库后断 DB 两列。
func TestImageTaskLogFinishRecordsAPIKeyUse(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "octopus.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	ctx := context.Background()
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	// 落账会往进程级 relay log 待落库队列写一行，必须清掉，否则污染同包兄弟用例。
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-async-log-user",
		Password: "test-password-123",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  1,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	apiKey := dbmodel.APIKey{UserID: user.ID, Name: "img-async-log-key", APIKey: "sk-img-async-log", Enabled: true}
	if err := op.APIKeyCreate(&apiKey, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}

	const (
		usedAt    = int64(1_800_000_000)
		requestIP = "203.0.113.24"
	)
	task := dbmodel.ImageTask{
		TaskID:       "imgtask-async-log-1",
		CreatedAt:    usedAt, // Finish 的 StartTime = time.Unix(CreatedAt, 0)
		OwnerTokenID: apiKey.ID,
		OwnerUserID:  user.ID,
		RequestIP:    requestIP,
		Model:        "img-async-log",
		RequestModel: "img-async-log",
		Endpoint:     dbmodel.ImageTaskEndpointGenerations,
		RequestBody:  `{"model":"img-async-log","prompt":"a fox"}`,
	}
	// 与执行器同序（internal/task/image_task_poll.go）：发包前后包住，然后终态落账。
	taskLog := NewImageTaskLog(task)
	taskLog.BeginUpstream()
	taskLog.BeginDispatch()
	taskLog.EndUpstream()
	taskLog.Finish(true, 200, `{"data":[{"url":"https://images.upstream.example/a.png"}]}`, "")

	assertAPIKeyLastUse(t, ctx, apiKey.ID, usedAt, requestIP)

	// 没有 Key 的任务（内部 / 无主）不能写任何 Key 行，也不能 panic。
	task.TaskID = "imgtask-async-log-2"
	task.OwnerTokenID = 0
	NewImageTaskLog(task).Finish(true, 200, "", "")
	assertAPIKeyLastUse(t, ctx, apiKey.ID, usedAt, requestIP)
}

// assertAPIKeyLastUse 断缓存与 DB 两处都记着这次使用：APIKeyRecordUse 只改内存 +
// 挂待落库表，所以先断缓存，再 flush 后断表里的 last_used_at / last_used_ip。
func assertAPIKeyLastUse(t *testing.T, ctx context.Context, apiKeyID int, wantAt int64, wantIP string) {
	t.Helper()
	cached, err := op.APIKeyGet(apiKeyID, ctx)
	if err != nil {
		t.Fatalf("get api key: %v", err)
	}
	if cached.LastUsedAt != wantAt || cached.LastUsedIP != wantIP {
		t.Fatalf("cached last used = %d %q, want %d %q", cached.LastUsedAt, cached.LastUsedIP, wantAt, wantIP)
	}
	if err := op.APIKeyLastUsedSaveDB(ctx); err != nil {
		t.Fatalf("flush api key last used: %v", err)
	}
	var row dbmodel.APIKey
	if err := db.GetDB().First(&row, apiKeyID).Error; err != nil {
		t.Fatalf("reload api key: %v", err)
	}
	if row.LastUsedAt != wantAt || row.LastUsedIP != wantIP {
		t.Fatalf("db last used = %d %q, want %d %q (last_used_at/last_used_ip)", row.LastUsedAt, row.LastUsedIP, wantAt, wantIP)
	}
}
