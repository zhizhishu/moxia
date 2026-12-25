package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestArchivePolicyPublishedOnSettingCommit(t *testing.T) {
	ctx := setupRelayLogTest(t)
	_ = ctx
	_ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false")
	_ = SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true")
	p0 := ArchivePolicySnapshot()
	if p0 == nil || p0.Enabled || p0.LogKeep {
		// LogKeep may be true only after refresh; Enabled must remain false.
		if p0 != nil && p0.Enabled {
			t.Fatalf("archive must default off: %+v", p0)
		}
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	p1 := ArchivePolicySnapshot()
	if p1 == nil || !p1.Enabled || !p1.LogKeep || p1.Generation == 0 {
		t.Fatalf("enabled policy not published: %+v", p1)
	}
	if err := SettingSetString(model.SettingKeyLogMode, model.LogModeNormal); err != nil {
		t.Fatal(err)
	}
	p2 := ArchivePolicySnapshot()
	if p2 == nil || p2.Generation != p1.Generation || !p2.Enabled {
		t.Fatalf("unrelated setting must not bump archive generation: %+v -> %+v", p1, p2)
	}
	if err := SettingSetInt(model.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}
	p3 := ArchivePolicySnapshot()
	if p3 == nil || p3.Generation == p2.Generation || !p3.UpstreamRequestBody {
		t.Fatalf("effective change must bump generation: %+v -> %+v", p2, p3)
	}
	if err := SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	p4 := ArchivePolicySnapshot()
	if p4 == nil || p4.Enabled || p4.Generation == p3.Generation {
		t.Fatalf("disable must publish disabled policy with new generation: %+v", p4)
	}
	_ = SettingSetInt(model.SettingKeyUpstreamRequestBodyLog, 0)
}

func TestArchivePolicyReadZeroAlloc(t *testing.T) {
	_ = SettingSetString(model.SettingKeyArchiveAsyncEnabled, "false")
	if allocs := testing.AllocsPerRun(1000, func() {
		_ = ArchivePolicySnapshot()
		if ArchiveCaptureEnabled() {
			t.Fatal("archive unexpectedly enabled")
		}
	}); allocs != 0 {
		t.Fatalf("policy read allocated %v", allocs)
	}
}
