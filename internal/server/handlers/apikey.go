package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerApikeyRoutes() {
	router.NewGroupRouter("/api/v1/apikey").
		Use(middleware.Auth()).
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/create", http.MethodPost).
				Handle(createAPIKey),
		).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listAPIKey),
		).
		AddRoute(
			router.NewRoute("/update", http.MethodPost).
				Handle(updateAPIKey),
		).
		AddRoute(
			router.NewRoute("/delete/:id", http.MethodDelete).
				Handle(deleteAPIKey),
		).
		AddRoute(
			router.NewRoute("/batch", http.MethodPost).
				Handle(batchAPIKey),
		).
		AddRoute(
			router.NewRoute("/usage", http.MethodGet).
				Handle(getAPIKeyUsage),
		).
		AddRoute(
			router.NewRoute("/models", http.MethodGet).
				Handle(listAPIKeyModels),
		)
	router.NewGroupRouter("/api/v1/apikey").
		Use(middleware.APIKeyAuth()).
		AddRoute(
			router.NewRoute("/stats", http.MethodGet).
				Handle(getStatsAPIKeyById),
		).
		AddRoute(
			router.NewRoute("/login", http.MethodGet).
				Handle(loginAPIKey),
		)
}

func createAPIKey(c *gin.Context) {
	var req model.APIKey
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	if !actor.IsAdmin() || req.UserID <= 0 {
		req.UserID = actor.ID
	}
	// 这里只建普通 Key。访客 Key 只能走 /api/v1/guestkey/create（AdminOnly）；
	// 请求体里带 guest / revoked_at 一律忽略，谁都不能经这里建出访客 Key。
	req.Guest = false
	req.RevokedAt = 0
	req.Note = ""
	req.APIKey = auth.GenerateAPIKey()
	if err := op.APIKeyCreate(&req, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	if actor.IsAdmin() && (len(req.AccessPlanIDs) > 0 || req.DefaultAccessPlanID > 0) {
		if err := op.APIKeyAccessPlanSet(req.ID, req.AccessPlanIDs, req.DefaultAccessPlanID, c.Request.Context()); err != nil {
			resp.Error(c, http.StatusInternalServerError, err.Error())
			return
		}
	}
	created, err := op.APIKeyGet(req.ID, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	respondAPIKey(c, actor, created)
}

func listAPIKey(c *gin.Context) {
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	scope, userID, ok := apiKeyListFilter(c, actor)
	if !ok {
		return
	}
	apiKeys, err := op.APIKeyList(c.Request.Context(), actor)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	// scope=mine 钉在 actor 自己；只给 user_id 时（仅管理员能活到这里）筛那个用户。
	// 两个都不带就不过滤 —— 无参行为与以前逐字一致（管理员全站非访客 / 普通用户本人）。
	if scope == apiKeyScopeMine || userID > 0 {
		owner := userID
		if owner <= 0 {
			owner = actor.ID
		}
		own := make([]model.APIKey, 0, len(apiKeys))
		for _, apiKey := range apiKeys {
			if apiKey.UserID == owner {
				own = append(own, apiKey)
			}
		}
		apiKeys = own
	}
	respondAPIKeyList(c, actor, apiKeys)
}

const (
	apiKeyScopeMine = "mine"
	apiKeyScopeAll  = "all"
)

// apiKeyListFilter 解析 scope / user_id。两个都不带 = 原有行为（管理员看全站非访客、
// 普通用户只看自己）。判定顺序：scope 语法(400) → user_id 语法(400) → mine+user_id
// 冲突(400) → all 越权(403) → user_id 越权(403)。
func apiKeyListFilter(c *gin.Context, actor model.User) (string, int, bool) {
	scope := strings.TrimSpace(c.Query("scope"))
	if scope != "" && scope != apiKeyScopeMine && scope != apiKeyScopeAll {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return "", 0, false
	}
	userID := 0
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return "", 0, false
		}
		userID = parsed
	}
	if scope == apiKeyScopeMine && userID > 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return "", 0, false
	}
	if scope == apiKeyScopeAll && !actor.IsAdmin() {
		resp.Error(c, http.StatusForbidden, "admin permission required")
		return "", 0, false
	}
	if userID > 0 && !actor.IsAdmin() && userID != actor.ID {
		resp.Error(c, http.StatusForbidden, "admin permission required")
		return "", 0, false
	}
	return scope, userID, true
}

func updateAPIKey(c *gin.Context) {
	var req model.APIKey
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	if err := op.APIKeyUpdate(&req, actor, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	if actor.IsAdmin() && (len(req.AccessPlanIDs) > 0 || req.DefaultAccessPlanID > 0) {
		if err := op.APIKeyAccessPlanSet(req.ID, req.AccessPlanIDs, req.DefaultAccessPlanID, c.Request.Context()); err != nil {
			resp.Error(c, http.StatusInternalServerError, err.Error())
			return
		}
	}
	updated, err := op.APIKeyGetScoped(req.ID, actor, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	respondAPIKey(c, actor, updated)
}

// respondAPIKey / respondAPIKeyList：下发 Key。管理员与普通用户拿到的是同一种形状——
// 风控审查的旧字段（request_audit / request_audit_threshold）已在 next-1129b 退役，
// 不再存在「按角色投影刷掉字段」的特例（model.APIKeyUserView 一并删除）。
func respondAPIKey(c *gin.Context, _ model.User, key model.APIKey) {
	resp.Success(c, key)
}

func respondAPIKeyList(c *gin.Context, _ model.User, keys []model.APIKey) {
	resp.Success(c, keys)
}

func deleteAPIKey(c *gin.Context) {
	id := c.Param("id")
	idNum, err := strconv.Atoi(id)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	if err := op.APIKeyDelete(idNum, actor, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func getStatsAPIKeyById(c *gin.Context) {
	id := c.GetInt("api_key_id")
	stats := model.NewStatsAPIKeyUsage(op.StatsAPIKeyGet(id))
	info, err := op.APIKeyGet(id, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	models, err := op.GroupListModelForAPIKey(id, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	var modelsString string
	if info.SupportedModels == "" {
		modelsString = strings.Join(models, ", ")
	} else {
		supportedModels := lo.Map(strings.Split(info.SupportedModels, ","), func(s string, _ int) string {
			return strings.TrimSpace(s)
		})
		models = lo.Filter(models, func(m string, _ int) bool {
			return lo.Contains(supportedModels, m)
		})
		modelsString = strings.Join(models, ", ")
	}
	info.SupportedModels = modelsString
	resp.Success(c, map[string]any{
		"stats": stats,
		"info":  info,
	})
}

func loginAPIKey(c *gin.Context) {
	resp.Success(c, nil)
}

// batchAPIKey 对一批 Key 做同一件事（启用 / 停用 / 删除），逐个报结果。形状同 /user/batch。
// 普通用户只能动自己的 Key：别人的 id 会出现在 failed 里（"API key not found"）。
func batchAPIKey(c *gin.Context) {
	var req model.APIKeyBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	result, err := op.APIKeyBatch(req, actor, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, result)
}

// getAPIKeyUsage 返回一把 Key 在 today / 7d / 30d / all 里的用量（形状同 /user/usage）。
func getAPIKeyUsage(c *gin.Context) {
	id, err := strconv.Atoi(c.Query("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	usage, err := op.APIKeyUsage(id, c.Query("range"), actor, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, usage)
}

// listAPIKeyModels 列出某个用户的 Key 能限定的模型。普通用户只看自己的；管理员可带 user_id 看别人的。
func listAPIKeyModels(c *gin.Context) {
	actor, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	userID := actor.ID
	if raw := c.Query("user_id"); raw != "" && actor.IsAdmin() {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
		userID = id
	}
	models, err := op.APIKeyModelsForUser(userID, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, models)
}
