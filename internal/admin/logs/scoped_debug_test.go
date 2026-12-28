package logs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func setupScopedDebugTestDB(t *testing.T) (context.Context, model.APIKey) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "scoped_debug_test.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	admin, err := op.UserCreate(model.UserCreateRequest{
		Username: "scoped-debug-admin",
		Password: "fixture-password",
		Role:     model.UserRoleAdmin,
		Status:   model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	key := model.APIKey{
		UserID:  admin.ID,
		Name:    "scoped-debug-fixture",
		APIKey:  "sk-test-scoped-debug-fixture",
		Enabled: true,
	}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	t.Cleanup(func() { _, _ = DisableScopedDebug(key.ID) })
	return ctx, key
}

func TestScopedDebugControlVerifiesKeyAndLifecycle(t *testing.T) {
	ctx, key := setupScopedDebugTestDB(t)

	if _, err := EnableScopedDebug(ctx, 0, 60); !errors.Is(err, ErrScopedDebugInvalidAPIKeyID) {
		t.Fatalf("zero id: %v", err)
	}
	if _, err := EnableScopedDebug(ctx, -1, 60); !errors.Is(err, ErrScopedDebugInvalidAPIKeyID) {
		t.Fatalf("negative id: %v", err)
	}
	if _, err := EnableScopedDebug(ctx, key.ID, -1); !errors.Is(err, ErrScopedDebugInvalidTTL) {
		t.Fatalf("negative ttl: %v", err)
	}
	if _, err := EnableScopedDebug(ctx, key.ID, ScopedDebugMaxTTLSeconds+1); !errors.Is(err, ErrScopedDebugInvalidTTL) {
		t.Fatalf("over max ttl: %v", err)
	}
	if _, err := EnableScopedDebug(ctx, key.ID+999999, 60); !errors.Is(err, ErrScopedDebugAPIKeyNotFound) {
		t.Fatalf("missing key: %v", err)
	}

	status := ScopedDebugStatus()
	if status.DefaultTTLSeconds != ScopedDebugDefaultTTLSeconds || status.MaxTTLSeconds != ScopedDebugMaxTTLSeconds || len(status.Entries) != 0 {
		t.Fatalf("initial status: %+v", status)
	}

	entry, err := EnableScopedDebug(ctx, key.ID, 0)
	if err != nil {
		t.Fatalf("enable default ttl: %v", err)
	}
	if entry.APIKeyID != key.ID || entry.RemainingSeconds < 1 || entry.RemainingSeconds > ScopedDebugDefaultTTLSeconds ||
		entry.ExpiresAt-entry.EnabledAt != int64(ScopedDebugDefaultTTLSeconds) {
		t.Fatalf("default ttl entry: %+v", entry)
	}
	status = ScopedDebugStatus()
	if len(status.Entries) != 1 || status.Entries[0].APIKeyID != key.ID {
		t.Fatalf("status after enable: %+v", status)
	}

	result, err := DisableScopedDebug(key.ID)
	if err != nil || !result.Disabled || result.APIKeyID != key.ID {
		t.Fatalf("disable: %+v err=%v", result, err)
	}
	if status := ScopedDebugStatus(); len(status.Entries) != 0 {
		t.Fatalf("status after disable: %+v", status)
	}
	result, err = DisableScopedDebug(key.ID)
	if err != nil || result.Disabled {
		t.Fatalf("second disable: %+v err=%v", result, err)
	}
	if _, err := DisableScopedDebug(0); !errors.Is(err, ErrScopedDebugInvalidAPIKeyID) {
		t.Fatalf("disable zero id: %v", err)
	}
}

func TestScopedDebugControlExpiresShortGrant(t *testing.T) {
	ctx, key := setupScopedDebugTestDB(t)

	if _, err := EnableScopedDebug(ctx, key.ID, 1); err != nil {
		t.Fatalf("enable 1s grant: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := ScopedDebugStatus()
		if len(status.Entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scoped debug grant did not expire: %+v", status.Entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
	result, err := DisableScopedDebug(key.ID)
	if err != nil || result.Disabled {
		t.Fatalf("disable expired grant: %+v err=%v", result, err)
	}
}
