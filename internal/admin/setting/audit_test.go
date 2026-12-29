package setting

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestAuditApplySerializesWholeSetting(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "config.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const key = model.SettingKeyRequestAudit
	first, err := op.ReadAuditSetting(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	ch := make(chan error, 2)
	for _, v := range []string{`{"enabled":false,"scope":"global"}`, `{"enabled":false,"scope":"off"}`} {
		go func(s string) {
			<-start
			_, err := SaveAudit(ctx, model.Setting{Key: key, Value: s}, first.Revision, 2)
			ch <- err
		}(v)
	}
	close(start)
	ok, conflict := 0, 0
	for i := 0; i < 2; i++ {
		switch e := <-ch; {
		case e == nil:
			ok++
		case errors.Is(e, op.ErrAuditRevisionConflict):
			conflict++
		default:
			t.Fatal(e)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("commits=%d conflicts=%d", ok, conflict)
	}
	winner, err := op.ReadAuditSetting(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if value, err := op.SettingGetString(key); err != nil || value != winner.Value || winner.Last.ID == 0 {
		t.Fatalf("cache diverged: %v", err)
	}
	if err := db.GetDB().Exec("CREATE TRIGGER fail_audit_write BEFORE INSERT ON audit_setting_changes BEGIN SELECT RAISE(ABORT,'test failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := SaveAudit(ctx, model.Setting{Key: key, Value: "{}"}, winner.Revision, 2); err == nil {
		t.Fatal("missing history must roll back")
	}
	if after, err := op.ReadAuditSetting(ctx, key); err != nil || after.Revision != winner.Revision {
		t.Fatal("stale after failed write")
	}
	if value, _ := op.SettingGetString(key); value != winner.Value {
		t.Fatal("cache published before commit")
	}
}

func TestRuleEditRejectsAmbiguousDocument(t *testing.T) {
	for _, raw := range []string{`{"rules":[],"rules":[{"id":"r","instructions":"old"}]}`, `{"rules":[{"id":"r","instructions":"old","INSTRUCTIONS":"other"}]}`, `{"rules":[{"id":"r","literals":["word"]}]}`} {
		if _, _, err := replaceInstruction(raw, "r", "new"); err == nil {
			t.Errorf("unsafe original accepted: %s", raw)
		}
	}
}
