package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/account"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/auth"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerUserRoutes() {
	router.NewGroupRouter("/api/v1/user").
		AddRoute(
			router.NewRoute("/registration-options", http.MethodGet).
				Handle(registrationOptions),
		).
		AddRoute(router.NewRoute("/logout", http.MethodPost).Handle(logout))

	router.NewGroupRouter("/api/v1/user").
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/login", http.MethodPost).
				Handle(login),
		).
		AddRoute(
			router.NewRoute("/register", http.MethodPost).
				Handle(register),
		).
		AddRoute(
			router.NewRoute("/send-verification-code", http.MethodPost).
				Handle(sendVerificationCode),
		)

	router.NewGroupRouter("/api/v1/user").
		Use(middleware.Auth()).
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/change-password", http.MethodPost).
				Handle(changePassword),
		).
		AddRoute(
			router.NewRoute("/change-username", http.MethodPost).
				Handle(changeUsername),
		).
		AddRoute(
			router.NewRoute("/status", http.MethodGet).
				Handle(status),
		).
		AddRoute(
			router.NewRoute("/check-in/status", http.MethodGet).
				Handle(checkInStatus),
		).
		AddRoute(
			router.NewRoute("/check-in", http.MethodPost).
				Handle(checkIn),
		)

	router.NewGroupRouter("/api/v1/user").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listUser),
		).
		AddRoute(
			router.NewRoute("/create", http.MethodPost).
				Handle(createUser),
		).
		AddRoute(
			router.NewRoute("/update", http.MethodPost).
				Handle(updateUser),
		).
		AddRoute(
			router.NewRoute("/reset-password", http.MethodPost).
				Handle(resetUserPassword),
		).
		AddRoute(
			router.NewRoute("/quota", http.MethodPost).
				Handle(updateUserQuota),
		).
		AddRoute(
			router.NewRoute("/delete/:id", http.MethodDelete).
				Handle(deleteUser),
		).
		AddRoute(
			router.NewRoute("/balance", http.MethodPost).
				Handle(adjustUserBalance),
		).
		AddRoute(
			router.NewRoute("/balance-log", http.MethodGet).
				Handle(listUserBalanceLog),
		).
		AddRoute(
			router.NewRoute("/usage", http.MethodGet).
				Handle(getUserUsage),
		).
		AddRoute(
			router.NewRoute("/batch", http.MethodPost).
				Handle(batchUser),
		).
		AddRoute(
			router.NewRoute("/access", http.MethodGet).
				Handle(listUserAccess),
		).
		AddRoute(
			router.NewRoute("/access/detail", http.MethodGet).
				Handle(getUserAccessDetail),
		).
		AddRoute(
			router.NewRoute("/access/config", http.MethodGet).
				Handle(getUserAccessConfig),
		).
		AddRoute(
			router.NewRoute("/telemetry", http.MethodGet).
				Handle(getUserClientTelemetry),
		)
}

func login(c *gin.Context) {
	var userLogin model.UserLogin
	if err := c.ShouldBindJSON(&userLogin); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	if retryAfter, ok := middleware.CheckLoginAllowed(c, userLogin.Username); !ok {
		middleware.RespondRateLimited(c, retryAfter, "too many failed login attempts, please try again later")
		return
	}
	result, err := account.Login(userLogin, auth.GenerateJWTToken, func() (string, int64, context.Context) {
		return middleware.ResolveClientIP(c), time.Now().Unix(), c.Request.Context()
	})
	if err != nil {
		if account.TokenFailed(err) {
			resp.Error(c, http.StatusInternalServerError, resp.ErrInternalServer)
			return
		}
		middleware.RecordLoginFailure(c, userLogin.Username)
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	middleware.RecordLoginSuccess(c, userLogin.Username)
	middleware.SetSessionCookie(c, result.Token, result.ExpireAt)
	resp.Success(c, result)
}

func logout(c *gin.Context) {
	if middleware.ReadSessionCookie(c) != "" && !middleware.VerifyCookieCSRF(c) {
		resp.Error(c, http.StatusForbidden, "cross-origin cookie request forbidden")
		return
	}
	middleware.ClearSessionCookie(c)
	resp.Success(c, "logged out")
}

func registrationOptions(c *gin.Context) {
	resp.Success(c, account.RegistrationOptions())
}

func register(c *gin.Context) {
	var userRegister model.UserRegister
	if err := c.ShouldBindJSON(&userRegister); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	if retryAfter, ok := middleware.AllowRegisterAttempt(c); !ok {
		middleware.RespondRateLimited(c, retryAfter, "too many registration attempts, please try again later")
		return
	}
	result, err := account.Register(userRegister, middleware.ResolveClientIP(c), c.Request.Context(), auth.GenerateJWTToken)
	if err != nil {
		if account.TokenFailed(err) {
			resp.Error(c, http.StatusInternalServerError, resp.ErrInternalServer)
			return
		}
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	middleware.SetSessionCookie(c, result.Token, result.ExpireAt)
	resp.Success(c, result)
}

func sendVerificationCode(c *gin.Context) {
	var req struct {
		Email string `json:"email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}

	// Use the trusted proxy resolver; only a verified administrator receives the admin scope.
	ipKey := middleware.ResolveClientIP(c)
	var bearer *string
	if authz := c.GetHeader("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		token := strings.TrimPrefix(authz, "Bearer ")
		bearer = &token
	}

	if err := account.SendVerificationCode(req.Email, ipKey, bearer, auth.VerifyJWTToken); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, "verification code sent")
}

func changePassword(c *gin.Context) {
	var user model.UserChangePassword
	if err := c.ShouldBindJSON(&user); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	userID := middleware.CurrentUserID(c)
	if retryAfter, ok := middleware.AllowSensitiveUserAction(c, "change_password", userID); !ok {
		middleware.RespondRateLimited(c, retryAfter, "too many password change attempts, please try again later")
		return
	}
	if err := account.ChangePassword(userID, user); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	middleware.ClearSessionCookie(c)
	resp.Success(c, "password changed successfully")
}

func changeUsername(c *gin.Context) {
	var user model.UserChangeUsername
	if err := c.ShouldBindJSON(&user); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	if err := account.ChangeUsername(middleware.CurrentUserID(c), user); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	middleware.ClearSessionCookie(c)
	resp.Success(c, "username changed successfully")
}

func status(c *gin.Context) {
	user, ok := middleware.CurrentUser(c)
	if !ok {
		resp.Error(c, http.StatusUnauthorized, resp.ErrUnauthorized)
		return
	}
	resp.Success(c, account.Profile(user))
}

func checkInStatus(c *gin.Context) {
	status, err := account.CheckInStatus(middleware.CurrentUserID(c), c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, status)
}

func checkIn(c *gin.Context) {
	result, err := account.CheckIn(middleware.CurrentUserID(c), c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, result)
}

func listUser(c *gin.Context) {
	users, err := account.ListUsers(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	// 管理列表用 AdminUserResponse：只有这里会带上「最近一次成功网页登录的可信 IP / 时间」。
	resp.Success(c, users)
}

func createUser(c *gin.Context) {
	var req model.UserCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	user, err := account.CreateUser(req, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, user)
}

// updateUser 是部分更新：请求里没带的字段保持原值（见 model.UserPatchRequest）。
// 旧客户端整条发，结果与以前一样；新的用户页只发改了的字段。
func updateUser(c *gin.Context) {
	var req model.UserPatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	user, err := account.PatchUser(req, middleware.CurrentUserID(c), c.Request.Context())
	if err != nil {
		// 方案被别人先改过：409 + 稳定错误码，前端据此提示「关掉重开再改」；不要重试。
		if errors.Is(err, op.ErrAccessPlanConflict) {
			resp.ErrorWithCode(c, http.StatusConflict, "user_plans_conflict", err.Error())
			return
		}
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, user)
}

func resetUserPassword(c *gin.Context) {
	var req model.UserResetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	if err := account.ResetPassword(req, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, nil)
}

// updateUserQuota 是旧的「直接改成」接口：把余额和月卡几项设成请求里的值。
// 只写余额 / 月卡这几列（用户名、身份、状态、备注、方案都不碰），余额有变化会记一条流水。
func updateUserQuota(c *gin.Context) {
	var req model.UserQuotaUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	user, err := account.UpdateQuota(req, middleware.CurrentUserID(c), c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, user)
}

func deleteUser(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.UserDelete(id, middleware.CurrentUserID(c), c.Request.Context()); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, nil)
}

// adjustUserBalance 加 / 减 / 直接改成一个用户的余额，并记一条流水。
// 加和减在库里是一条 balance = balance ± ? 的 UPDATE，不会盖掉同时发生的扣费。
func adjustUserBalance(c *gin.Context) {
	var req model.UserBalanceAdjustRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := account.AdjustBalance(c.Request.Context(), req, middleware.CurrentUserID(c))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, result)
}

func listUserBalanceLog(c *gin.Context) {
	id, err := strconv.Atoi(c.Query("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if c.Query("view") == "refund_owed" {
		before, parseErr := strconv.ParseInt(firstNonEmpty(c.Query("before"), "0"), 10, 64)
		if parseErr != nil || before < 0 {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
		page, readErr := op.AdminRefundOwedList(c.Request.Context(), id, before, 20)
		if readErr != nil {
			resp.Error(c, http.StatusInternalServerError, "cannot load outstanding refunds")
			return
		}
		resp.Success(c, page)
		return
	}
	logs, err := op.UserBalanceLogList(id, limit, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, logs)
}

// getUserUsage 返回一个用户在 today / 7d / 30d / all 里的用量（总数、每天花费、常用模型）。
func getUserUsage(c *gin.Context) {
	id, err := strconv.Atoi(c.Query("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	usage, err := op.UserUsage(id, c.Query("range"), c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, usage)
}

// batchUser 对一批用户做同一件事（启用 / 停用 / 加余额 / 改方案 / 删除），逐个报结果。
func batchUser(c *gin.Context) {
	var req model.UserBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := op.UserBatch(req, middleware.CurrentUserID(c), c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, result)
}

// listUserAccess 给用户列表：每个有记录的用户最近一次的 IP / 客户端，以及「异常切换」提示。仅管理员。
func listUserAccess(c *gin.Context) {
	summaries, err := op.UserAccessSummaries(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, summaries)
}

// getUserAccessConfig 给设置页「风控等级」：当前生效的阈值 + 各预设的阈值。仅管理员。
// 改等级走通用的 /setting/set（user_access_alert_* 几个 key）。
func getUserAccessConfig(c *gin.Context) {
	resp.Success(c, op.UserAccessAlertSettingsGet())
}

// getUserAccessDetail 给用户抽屉：这个人用过的 IP、客户端（次数 / 最近时间 / 哪把 key）。仅管理员。
func getUserAccessDetail(c *gin.Context) {
	id, err := strconv.Atoi(c.Query("id"))
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	detail, err := op.UserAccessDetailGet(id, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, detail)
}

// getUserClientTelemetry 给用户抽屉「客户端指纹」：?id=用户 [&key=Key]，或只给 ?key=Key
// （按 Key 看，比如管理员名下发给别人用的 Key）。仅管理员。
func getUserClientTelemetry(c *gin.Context) {
	userID, apiKeyID := 0, 0
	if v := c.Query("id"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
		userID = n
	}
	if v := c.Query("key"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
		apiKeyID = n
	}
	if userID == 0 && apiKeyID == 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	detail, err := op.UserClientDetailGet(c.Request.Context(), userID, apiKeyID)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, detail)
}
