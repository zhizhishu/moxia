package handlers

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	adminsetting "github.com/zhizhishu/moxia/internal/admin/setting"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
	"github.com/zhizhishu/moxia/internal/task"
)

// authMethodJWT is the marker middleware.Auth writes into the gin context when the
// request was authenticated by a real admin LOGIN session (a short-lived JWT). The
// only other value it writes is "admin_token" — the long-lived automation credential.
const authMethodJWT = "jwt"

// errAdminLoginRequired is the ONE refusal wording shared by every endpoint that must
// not answer an automation credential (the admin access token) — the secret read and
// the full-site backup. Same sentence everywhere so the answer cannot be used to probe
// which endpoint is guarded.
const errAdminLoginRequired = "请先用管理员账号登录"

// requireAdminLogin reports whether the request may touch site-wide secrets, and writes
// the 403 refusal itself when it may not. Whitelist + fail-closed: ONLY an exact "jwt"
// marker passes, so a missing marker (handler mounted outside middleware.Auth, or a
// future auth kind) is denied instead of silently trusted — the earlier blacklist
// (`== "admin_token"`) let a missing/unknown marker straight through.
//
// Why it exists: the admin access token is meant for a script, and a script credential
// must never be able to read back the credential it is using, nor pull a backup that
// carries every plaintext key of the site (admin token, SMTP password, channel keys).
func requireAdminLogin(c *gin.Context) bool {
	if c.GetString("auth_method") == authMethodJWT {
		return true
	}
	resp.Error(c, http.StatusForbidden, errAdminLoginRequired)
	return false
}

func registerSettingRoutes() {
	router.NewGroupRouter("/api/v1/setting").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(getSettingList),
		).
		AddRoute(
			router.NewRoute("/set", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(setSetting),
		).
		AddRoute(
			router.NewRoute("/secret", http.MethodGet).
				Handle(getSettingSecret),
		).
		AddRoute(
			router.NewRoute("/export", http.MethodGet).
				Handle(exportDB),
		).
		AddRoute(
			router.NewRoute("/import", http.MethodPost).
				Handle(importDB),
		).
		AddRoute(
			// 压缩数据库：只读大小信息 + 手动触发一次 VACUUM（仅 SQLite）。
			router.NewRoute("/database", http.MethodGet).
				Handle(getDBCompactInfo),
		).
		AddRoute(
			router.NewRoute("/database/compact", http.MethodPost).
				Handle(runDBCompact),
		)
}

func getDBCompactInfo(c *gin.Context) {
	resp.Success(c, op.DBCompactInfoGet(c.Request.Context()))
}

// runDBCompact 立即压缩一次数据库。已有压缩/回收在跑时回 409，不排队；
// 非 SQLite 回 400（前端本来就不显示按钮，这里是兜底）。
func runDBCompact(c *gin.Context) {
	result, err := op.DBCompactNow(c.Request.Context())
	switch {
	case errors.Is(err, op.ErrDBCompactBusy):
		resp.Error(c, http.StatusConflict, err.Error())
		return
	case errors.Is(err, op.ErrDBCompactUnsupported):
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

func getSettingList(c *gin.Context) {
	settings, err := adminsetting.List(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	versions, err := adminsetting.ListAuditVersions(c.Request.Context(), settings)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "读取审查版本失败")
		return
	}
	resp.Success(c, versions)
}

// getSettingSecret returns the PLAINTEXT of the ONE secret the Settings page must be
// able to show and copy: the admin access token. Guard rails that keep this from
// becoming a generic "read any secret" endpoint:
//   - `key` must be SettingKeyAdminToken (anything else is 400);
//   - only a real logged-in admin session may read it: requireAdminLogin refuses
//     everyone else with 403 (an automation credential must never be able to read
//     back the credential it is using), whitelist + fail-closed;
//   - a token supplied by the MOXIA_ADMIN_TOKEN env var is NOT exported (source
//     "env" with an empty value); the page only tells the operator to manage it in
//     the deployment config. The pre-rename OCTOPUS_ADMIN_TOKEN is no longer read at
//     all (conf.Env only ever reads MOXIA_<SUFFIX>), so it cannot be a fallback here;
//   - Cache-Control: no-store so the plaintext never lands in a browser/proxy cache;
//   - the value is never logged, never put in an error string, never fmt-printed.
func getSettingSecret(c *gin.Context) {
	key := c.Query("key")
	if key != string(model.SettingKeyAdminToken) {
		resp.Error(c, http.StatusBadRequest, "unsupported setting key")
		return
	}
	if !requireAdminLogin(c) {
		return
	}

	c.Header("Cache-Control", "no-store")

	value, source, err := adminsetting.AdminToken()
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "failed to read setting")
		return
	}

	resp.Success(c, gin.H{"key": key, "value": value, "source": source})
}

func setSetting(c *gin.Context) {
	var req struct {
		model.Setting
		ExpectedRevision string `json:"expected_revision"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	setting := req.Setting
	if op.VersionedAuditKey(setting.Key) {
		updated, err := adminsetting.SaveAudit(c.Request.Context(), setting, req.ExpectedRevision, middleware.CurrentUserID(c))
		if err != nil {
			auditSettingError(c, err)
			return
		}
		resp.Success(c, updated)
		return
	}
	// Red-team prompts are executable experiment settings. The general settings
	// endpoint must not let long-lived automation admin tokens bypass the
	// lab's real-login requirement.
	if setting.Key == model.SettingKeyRedTeamLabConfig && !requireAdminLogin(c) {
		return
	}
	updated, err := adminsetting.Save(c.Request.Context(), setting, task.Update)
	if err != nil {
		status := http.StatusInternalServerError
		if adminsetting.IsInvalid(err) {
			status = http.StatusBadRequest
		}
		resp.Error(c, status, err.Error())
		return
	}
	setting = updated
	resp.Success(c, setting)
}

// exportDB streams the whole-site backup. It dumps settings (including the plaintext
// admin access token, SMTP password and channel keys) verbatim, so it is guarded by the
// same admin-LOGIN requirement as getSettingSecret: a script holding the admin access
// token must not be able to download every secret of the site. A logged-in admin is
// unaffected — the backup stays a faithful, unredacted migration package.
func requireBackupLogin(c *gin.Context) bool {
	if !requireAdminLogin(c) {
		return false
	}
	admin, active, err := op.RelayLogStreamViewerState(c.Request.Context(), middleware.CurrentUserID(c))
	if err != nil || !admin || !active {
		resp.Error(c, http.StatusForbidden, errAdminLoginRequired)
		return false
	}
	return true
}

func exportDB(c *gin.Context) {
	if !requireBackupLogin(c) {
		return
	}

	includeLogs, _ := strconv.ParseBool(c.DefaultQuery("include_logs", "false"))
	includeStats, _ := strconv.ParseBool(c.DefaultQuery("include_stats", "false"))

	dump, err := op.DBExportAll(c.Request.Context(), includeLogs, includeStats)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	if !requireBackupLogin(c) {
		return
	}
	c.Header("Content-Type", "application/json")
	// The backup carries every plaintext secret of the site (admin token, SMTP
	// password, channel keys); no-store keeps it out of a browser or proxy cache.
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", "attachment; filename=\"moxia-export-"+time.Now().Format("20060102150405")+".json\"")
	c.JSON(http.StatusOK, dump)
}

// importDB merges an uploaded backup, which can overwrite site settings (including the
// admin access token and SMTP password), so it is guarded by the same admin-LOGIN
// requirement as getSettingSecret. The check runs BEFORE the body is read, so a script
// credential cannot even make the server ingest its payload.
func importDB(c *gin.Context) {
	if !requireBackupLogin(c) {
		return
	}

	var dump model.DBDump

	contentType := c.GetHeader("Content-Type")
	if strings.Contains(contentType, "multipart/form-data") {
		fh, err := c.FormFile("file")
		if err != nil {
			resp.Error(c, http.StatusBadRequest, "missing upload file field 'file'")
			return
		}
		f, err := fh.Open()
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		defer f.Close()
		body, err := io.ReadAll(f)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := decodeDBDump(body, &dump); err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := decodeDBDump(body, &dump); err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
	}

	result, committed, err := adminsetting.Import(op.WithBackupActor(c.Request.Context(), middleware.CurrentUserID(c)), &dump)
	if err != nil {
		if committed {
			resp.Error(c, http.StatusInternalServerError, "import was committed but cache refresh failed; retry the import or restart the service")
			return
		}
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	resp.Success(c, result)
}

func decodeDBDump(body []byte, dump *model.DBDump) error {
	return adminsetting.DecodeDBDump(body, dump)
}
