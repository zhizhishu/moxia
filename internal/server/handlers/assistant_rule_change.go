package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	adminsetting "github.com/zhizhishu/moxia/internal/admin/setting"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

func auditSettingError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, op.ErrAuditRevisionMissing):
		resp.ErrorWithCode(c, http.StatusPreconditionRequired, "audit_revision_required", err.Error())
	case errors.Is(err, op.ErrAuditRevisionConflict):
		resp.ErrorWithCode(c, http.StatusConflict, "audit_revision_conflict", err.Error())
	case errors.Is(err, op.ErrAuditIdentityChanged):
		resp.Error(c, http.StatusForbidden, err.Error())
	case adminsetting.IsInvalid(err):
		resp.Error(c, http.StatusBadRequest, err.Error())
	default:
		resp.Error(c, http.StatusInternalServerError, "审查设置未保存，请检查配置或稍后重试")
	}
}

// Deliberately not a model tool. The browser reads the proposed target before
// submitting and prompts for the signed-in administrator's password in the
// private panel. Neither the password nor the settings snapshot enters chat.
func assistantEditableRules(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	c.Header("Cache-Control", "no-store")
	data, err := adminsetting.EditableAuditRules(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "无法读取已保存的决策规则")
		return
	}
	resp.Success(c, data)
}

func assistantApplyRule(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	c.Header("Cache-Control", "no-store")
	var in struct {
		Revision     string `json:"revision"`
		RuleID       string `json:"rule_id"`
		Instructions string `json:"instructions"`
		Password     string `json:"password"`
		Confirm      bool   `json:"confirm"`
	}
	if bindAssistantJSON(c, &in, 48<<10) != nil || !in.Confirm || in.Revision == "" || in.RuleID == "" || in.Password == "" || len(in.Password) > 72 {
		resp.Error(c, http.StatusBadRequest, "请在小墨窗口核对规则、输入密码并确认")
		return
	}
	admin, ok := middleware.CurrentUser(c)
	if !ok || !admin.IsActive() || !admin.IsAdmin() || admin.ID <= 0 {
		resp.Error(c, http.StatusForbidden, "需要已登录的管理员")
		return
	}
	if retry, allowed := middleware.AllowSensitiveUserAction(c, "assistant_rule", admin.ID); !allowed {
		middleware.RespondRateLimited(c, retry, "确认次数过多，请稍后重试")
		return
	}
	if err := admin.ComparePassword(in.Password); err != nil {
		resp.Error(c, http.StatusForbidden, "管理员密码不正确")
		return
	}
	in.Password = ""
	updated, err := adminsetting.ApplyRuleInstructions(c.Request.Context(), admin, in.Revision, in.RuleID, in.Instructions)
	if err != nil {
		auditSettingError(c, err)
		return
	}
	resp.Success(c, gin.H{"revision": updated.Revision, "change_id": updated.Last.ID, "rule_id": updated.Last.RuleID})
}

func auditSettingHistory(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	c.Header("Cache-Control", "no-store")
	if raw, ok := c.GetQuery("change_id"); ok {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			resp.Error(c, http.StatusBadRequest, "请选择有效的变更")
			return
		}
		trend, err := op.ObserveAuditChange(c.Request.Context(), id, time.Now())
		if errors.Is(err, op.ErrAuditChangeNotFound) {
			resp.Error(c, http.StatusNotFound, "没有对应的规则变更")
			return
		}
		if err != nil {
			resp.Error(c, http.StatusInternalServerError, "读取变更前后的记录失败")
			return
		}
		resp.Success(c, trend)
		return
	}
	rows, err := op.RecentAuditChanges(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "读取变更记录失败")
		return
	}
	resp.Success(c, rows)
}
