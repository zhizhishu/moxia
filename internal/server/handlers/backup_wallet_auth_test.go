package handlers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestMX10PrivateWalletBackupRequiresCurrentAdminLogin(t *testing.T) {
	ctx := setupSettingAuthTestDB(t)
	admin := seedSettingAuthSiteSecrets(t, ctx)
	token := jwtBearer(t, admin)
	const private = "only-in-synthetic-wallet-backup"
	j := model.BatchImageJob{BatchID: "fixture_wallet_auth", RequestJSON: private}
	if err := db.GetDB().Create(&j).Error; err != nil {
		t.Fatal(err)
	}
	engine := newSettingGroupRouter()
	get := func(bearer string, allowed bool) {
		t.Helper()
		rec := doSettingAuthRequest(engine, http.MethodGet, "/api/v1/setting/export", bearer, nil)
		if (rec.Code == http.StatusOK) != allowed || strings.Contains(rec.Body.String(), private) != allowed {
			t.Fatalf("backup authorization: status=%d allowed=%v", rec.Code, allowed)
		}
		if allowed && rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("sensitive recovery image is cacheable")
		}
	}
	get(token, true)
	get(adminTokenBearer(), false)
	// Change the primary only; the login and this process's role cache stay stale.
	if err := db.GetDB().Model(&admin).UpdateColumn("role", model.UserRoleUser).Error; err != nil {
		t.Fatal(err)
	}
	get(token, false)
	rec := doSettingAuthRequest(engine, http.MethodPost, "/api/v1/setting/import", token, []byte("not JSON"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked login reached import parser: %v", rec.Code)
	}
}
