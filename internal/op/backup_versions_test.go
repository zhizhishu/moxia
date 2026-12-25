package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestIncrementalBackupReissuesLocalChannelAndKeyVersions(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	vip := planBySlug(t, ctx, "vip")

	local := model.Channel{Name: "local-version-channel", Enabled: true, Model: "local-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "local-key-A"}}}
	if err := ChannelCreate(&local, ctx); err != nil {
		t.Fatal(err)
	}
	loaded, err := ChannelGet(local.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	rev := loaded.ConfigRevision
	newMaterial := "local-key-B"
	rotated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: local.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: loaded.Keys[0].ID, ChannelKey: &newMaterial}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.CredentialGeneration != 2 || rotated.ConfigRevision != 2 {
		t.Fatalf("precondition local version = %d/%d, want 2/2", rotated.ConfigRevision, rotated.CredentialGeneration)
	}
	localKeyID := rotated.Keys[0].ID

	dump := &model.DBDump{
		Version: 3,
		Channels: []model.Channel{
			// Existing local id with hostile external versions: must be skipped, not overwrite local.
			{ID: local.ID, Name: "foreign-overwrite", Enabled: true, Model: "foreign-model", ConfigRevision: 99, CredentialGeneration: 77},
			// New id carrying hostile external versions: local fresh 1/1 must be issued.
			{ID: 9001, Name: "imported-versioned", Enabled: true, Model: "imported-model", ConfigRevision: 99, CredentialGeneration: 77},
		},
		ChannelKeys: []model.ChannelKey{
			{ID: 9101, ChannelID: 9001, Enabled: true, ChannelKey: "imported-key", CredentialGeneration: 88},
			{ID: 9102, ChannelID: local.ID, Enabled: true, ChannelKey: "imported-local-key", CredentialGeneration: 88},
		},
		AccessPlanChannels: []model.AccessPlanChannel{
			{ID: 9201, PlanID: vip.ID, ChannelID: local.ID},
		},
	}
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("incremental import: %v", err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}

	var imported model.Channel
	if err := db.GetDB().WithContext(ctx).First(&imported, 9001).Error; err != nil {
		t.Fatalf("read imported channel: %v", err)
	}
	if imported.ConfigRevision != 1 || imported.CredentialGeneration != 1 {
		t.Fatalf("imported channel trusted external version: rev/gen=%d/%d, want local 1/1", imported.ConfigRevision, imported.CredentialGeneration)
	}
	var importedKey model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&importedKey, 9101).Error; err != nil {
		t.Fatalf("read imported key: %v", err)
	}
	if importedKey.CredentialGeneration != 1 {
		t.Fatalf("imported key generation = %d, want parent local generation 1", importedKey.CredentialGeneration)
	}
	var localImportedKey model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&localImportedKey, 9102).Error; err != nil {
		t.Fatalf("read imported local key: %v", err)
	}
	if localImportedKey.CredentialGeneration != rotated.CredentialGeneration {
		t.Fatalf("imported key for existing channel got generation %d, want local %d", localImportedKey.CredentialGeneration, rotated.CredentialGeneration)
	}
	var localRow model.Channel
	if err := db.GetDB().WithContext(ctx).First(&localRow, local.ID).Error; err != nil {
		t.Fatalf("read local channel: %v", err)
	}
	if localRow.Name != "local-version-channel" || localRow.CredentialGeneration != rotated.CredentialGeneration {
		t.Fatalf("import overwrote existing local channel: %+v", localRow)
	}
	if localRow.ConfigRevision != rotated.ConfigRevision+1 {
		t.Fatalf("access-plan import did not bump existing channel revision locally: got %d want %d", localRow.ConfigRevision, rotated.ConfigRevision+1)
	}
	var localKeyRow model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&localKeyRow, localKeyID).Error; err != nil {
		t.Fatalf("read local key: %v", err)
	}
	if localKeyRow.CredentialGeneration != rotated.CredentialGeneration || localKeyRow.ChannelKey != newMaterial {
		t.Fatalf("existing local key changed during import: %+v", localKeyRow)
	}
}

func TestIncrementalBackupV4ReissuesVersionsWithWalletSection(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	local := model.Channel{Name: "v4-local-channel", Enabled: true, Model: "v4-local-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "v4-local-key"}}}
	if err := ChannelCreate(&local, ctx); err != nil {
		t.Fatal(err)
	}
	loaded, err := ChannelGet(local.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load local channel: %v %+v", err, loaded)
	}
	rev := loaded.ConfigRevision
	rotated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: local.ID, ExpectedRevision: &rev,
		KeysToUpdate: []model.ChannelKeyUpdateRequest{{ID: loaded.Keys[0].ID, ChannelKey: casStrPtr("v4-local-key-2")}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	dump := &model.DBDump{
		Version: 4,
		Channels: []model.Channel{
			{ID: 9401, Name: "v4-imported", Enabled: true, Model: "v4-imported-model", ConfigRevision: 50, CredentialGeneration: 60},
			{ID: local.ID, Name: "v4-overwrite-attempt", Enabled: true, Model: "x", ConfigRevision: 99, CredentialGeneration: 99},
		},
		ChannelKeys: []model.ChannelKey{
			{ID: 9501, ChannelID: 9401, Enabled: true, ChannelKey: "v4-imported-key", CredentialGeneration: 77},
			{ID: 9502, ChannelID: local.ID, Enabled: true, ChannelKey: "v4-local-new-key", CredentialGeneration: 77},
		},
		Wallet: &model.WalletBackup{
			Jobs: []model.BackupBatchImageJob{}, Items: []model.BackupBatchImageItem{},
			Ledger: []model.BackupUserBalanceLog{}, Policies: []model.BackupUserQuotaPolicy{},
			Windows: []model.BackupUserQuotaWindow{}, Receipts: []model.BackupUserQuotaReceipt{},
		},
	}
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("v4 import: %v", err)
	}
	var imported model.Channel
	if err := db.GetDB().WithContext(ctx).First(&imported, 9401).Error; err != nil {
		t.Fatal(err)
	}
	if imported.ConfigRevision != 1 || imported.CredentialGeneration != 1 {
		t.Fatalf("v4 imported channel versions = %d/%d, want 1/1", imported.ConfigRevision, imported.CredentialGeneration)
	}
	var importedKey model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&importedKey, 9501).Error; err != nil {
		t.Fatal(err)
	}
	if importedKey.CredentialGeneration != 1 {
		t.Fatalf("v4 imported key generation = %d, want 1", importedKey.CredentialGeneration)
	}
	var localNewKey model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&localNewKey, 9502).Error; err != nil {
		t.Fatal(err)
	}
	if localNewKey.CredentialGeneration != rotated.CredentialGeneration {
		t.Fatalf("v4 imported key for local channel generation = %d, want %d", localNewKey.CredentialGeneration, rotated.CredentialGeneration)
	}
	var localRow model.Channel
	if err := db.GetDB().WithContext(ctx).First(&localRow, local.ID).Error; err != nil {
		t.Fatal(err)
	}
	if localRow.Name != "v4-local-channel" || localRow.ConfigRevision != rotated.ConfigRevision || localRow.CredentialGeneration != rotated.CredentialGeneration {
		t.Fatalf("v4 import overwrote existing local channel: %+v", localRow)
	}
}
