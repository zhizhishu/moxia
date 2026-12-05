package op

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"gorm.io/gorm"
)

func resetFingerprintInstanceForTest() {
	fingerprintInstanceMu.Lock()
	fingerprintInstanceID = ""
	fingerprintInstancePersisted = false
	fingerprintInstanceMu.Unlock()
	settingCache.Del(model.SettingKeyFingerprintInstanceID)
}

func setupFingerprintInstanceTest(t *testing.T) {
	t.Helper()
	if err := initTestDB(filepath.Join(t.TempDir(), "moxia.db")); err != nil {
		t.Fatalf("init DB: %v", err)
	}
	resetFingerprintInstanceForTest()
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyFingerprintInstanceID)).Delete(&model.Setting{}).Error; err != nil {
		t.Fatalf("remove prior instance seed: %v", err)
	}
	t.Cleanup(func() {
		// db.Close leaves its global handle non-nil. Keep a truly persisted process
		// seed for subsequent preset-only tests, as a running deployment would.
		if _, err := EnsureFingerprintInstanceID(); err != nil {
			t.Errorf("persist seed before closing test DB: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Errorf("close DB: %v", err)
		}
	})
}

func persistedFingerprintInstanceForTest(t *testing.T) string {
	t.Helper()
	var rows []model.Setting
	if err := db.GetDB().Where(model.SettingKeyIs(model.SettingKeyFingerprintInstanceID)).Find(&rows).Error; err != nil {
		t.Fatalf("read persisted instance: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("persisted instance rows = %d, want exactly one", len(rows))
	}
	return rows[0].Value
}

func TestFingerprintInstanceIDPersistsAndReloads(t *testing.T) {
	setupFingerprintInstanceTest(t)
	// Exercise the real startup entry point, not only an isolated seed helper.
	if err := InitCache(); err != nil {
		t.Fatalf("initialize caches: %v", err)
	}
	first := FingerprintInstanceID()
	if raw, err := hex.DecodeString(first); err != nil || len(raw) != 32 {
		t.Fatalf("instance seed = %q, want 32 random bytes encoded as hex", first)
	}
	if stored := persistedFingerprintInstanceForTest(t); stored != first {
		t.Fatalf("persisted seed = %q, want %q", stored, first)
	}
	if cached, _ := snapshot.Settings.Get(model.SettingKeyFingerprintInstanceID); cached != first {
		t.Fatalf("snapshot seed = %q, want %q", cached, first)
	}
	resetFingerprintInstanceForTest()
	if err := settingRefreshCache(context.Background()); err != nil {
		t.Fatalf("refresh settings after simulated restart: %v", err)
	}
	if second := FingerprintInstanceID(); second != first {
		t.Fatalf("seed changed after simulated restart: %q -> %q", first, second)
	}
	if got := snapshot.ClaudeFingerprintDeviceID(); got != ClaudeFingerprintDeviceIDForSeed(first) {
		t.Fatalf("snapshot seed provider is not registered: device = %q", got)
	}
}

func TestFingerprintInstanceIDConcurrentFirstUse(t *testing.T) {
	setupFingerprintInstanceTest(t)
	const callers = 32
	var wg sync.WaitGroup
	results := make(chan string, callers)
	errorsFound := make(chan error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			value, err := EnsureFingerprintInstanceID()
			if err != nil {
				errorsFound <- err
				return
			}
			results <- value
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errorsFound)
	for err := range errorsFound {
		t.Errorf("concurrent initialization: %v", err)
	}
	winner := persistedFingerprintInstanceForTest(t)
	for got := range results {
		if got != winner {
			t.Errorf("concurrent seed = %q, database winner = %q", got, winner)
		}
	}
	if got := FingerprintInstanceID(); got != winner {
		t.Fatalf("process cache = %q, want database winner %q", got, winner)
	}
}

func TestFingerprintInstanceIDReadsCompetingInsertWinner(t *testing.T) {
	setupFingerprintInstanceTest(t)
	const winner = "competing-process-winner"
	const callback = "test:fingerprint_competing_insert"
	inserted := false
	if err := db.GetDB().Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if inserted || tx.Statement.Table != "settings" {
			return
		}
		row, ok := tx.Statement.Dest.(*model.Setting)
		if !ok || row.Key != model.SettingKeyFingerprintInstanceID {
			return
		}
		inserted = true
		if err := db.GetDB().Create(&model.Setting{Key: row.Key, Value: winner}).Error; err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register competing insert: %v", err)
	}
	t.Cleanup(func() { db.GetDB().Callback().Create().Remove(callback) })
	got, err := EnsureFingerprintInstanceID()
	if err != nil || got != winner {
		t.Fatalf("initialization = %q, %v; want actual winner %q", got, err, winner)
	}
	if stored := persistedFingerprintInstanceForTest(t); stored != winner {
		t.Fatalf("stored winner = %q, want %q", stored, winner)
	}
}

func TestFingerprintInstanceIDPreservesExistingBytes(t *testing.T) {
	setupFingerprintInstanceTest(t)
	const existing = "  persisted-seed-with-whitespace\n"
	if err := db.GetDB().Create(&model.Setting{Key: model.SettingKeyFingerprintInstanceID, Value: existing}).Error; err != nil {
		t.Fatalf("insert existing seed: %v", err)
	}
	// No InitCache: the public accessor must still use the persistent path.
	if got := FingerprintInstanceID(); got != existing {
		t.Fatalf("existing seed = %q, want exact bytes %q", got, existing)
	}
	resetFingerprintInstanceForTest()
	if got := FingerprintInstanceID(); got != existing {
		t.Fatalf("reloaded seed = %q, want exact bytes %q", got, existing)
	}
}

func TestFingerprintInstanceIDRepairsBlankRow(t *testing.T) {
	setupFingerprintInstanceTest(t)
	if err := db.GetDB().Create(&model.Setting{Key: model.SettingKeyFingerprintInstanceID}).Error; err != nil {
		t.Fatalf("insert blank seed: %v", err)
	}
	got, err := EnsureFingerprintInstanceID()
	if err != nil || len(got) != 64 {
		t.Fatalf("repair blank seed = %q, %v", got, err)
	}
	if stored := persistedFingerprintInstanceForTest(t); stored != got {
		t.Fatalf("stored repaired seed = %q, want %q", stored, got)
	}
}

func TestFingerprintInstanceIDSurfacesDatabaseFailure(t *testing.T) {
	setupFingerprintInstanceTest(t)
	const callback = "test:fingerprint_reject_insert"
	failure := errors.New("injected fingerprint insert failure")
	if err := db.GetDB().Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatalf("register insert failure: %v", err)
	}
	t.Cleanup(func() { db.GetDB().Callback().Create().Remove(callback) })
	if _, err := EnsureFingerprintInstanceID(); !errors.Is(err, failure) {
		t.Fatalf("initialization error = %v, want injected failure", err)
	}
	if settingCache.Exists(model.SettingKeyFingerprintInstanceID) {
		t.Fatal("failed insertion must not publish an ephemeral seed")
	}
	defer func() {
		if recover() == nil {
			t.Error("string-only accessor must not silently discard persistence errors")
		}
	}()
	FingerprintInstanceID()
}

func TestFingerprintMoxiaGoldenDerivations(t *testing.T) {
	setupFingerprintInstanceTest(t)
	const seed = "moxia-golden-seed"
	if err := db.GetDB().Create(&model.Setting{Key: model.SettingKeyFingerprintInstanceID, Value: seed}).Error; err != nil {
		t.Fatalf("insert golden seed: %v", err)
	}
	// Independently precomputed SHA-256 / RFC 4122 UUIDv5 (OID namespace),
	// not expectations derived by the implementation under test.
	const device = "65957f7bb2436cf2c1012c2c0f9e15801594d01fd5c04919c4195fc2c8bc3042"
	const installation = "7578ab49-5d8c-5072-a483-18b4a3eecdf3"
	for _, input := range []string{seed, "  " + seed + "\n", ""} {
		if got := ClaudeFingerprintDeviceIDForSeed(input); got != device {
			t.Errorf("op device(%q) = %q, want %q", input, got, device)
		}
		if got := snapshot.ClaudeFingerprintDeviceIDForSeed(input); got != device {
			t.Errorf("snapshot device(%q) = %q, want %q", input, got, device)
		}
		if got := CodexInstallationIDForSeed(input); got != installation {
			t.Errorf("op installation(%q) = %q, want %q", input, got, installation)
		}
		if got := snapshot.CodexInstallationIDForSeed(input); got != installation {
			t.Errorf("snapshot installation(%q) = %q, want %q", input, got, installation)
		}
	}
	const profile = "8b61452cdf12cd71273a53edd65087e50b27eec1c3ff1b1f7512ec4804dcc25c"
	if got := deriveProfileSeed(2); got != profile {
		t.Errorf("profile seed = %q, want %q", got, profile)
	}
}
