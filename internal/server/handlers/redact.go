package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/redact"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

// Credential-redaction admin endpoints. The test endpoint lets the operator
// verify the redact->restore round trip with a synthetic sample from the
// redaction management page before enabling it on live channels.

type redactTestRequest struct {
	Text  string `json:"text" binding:"required"`
	Flags string `json:"flags"`
}

type redactTestResponse struct {
	Redacted string `json:"redacted"`
	Restored string `json:"restored"`
	Count    int    `json:"count"`
}

func registerRedactRoutes() {
	router.NewGroupRouter("/api/v1/redact").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/test", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(postRedactTest),
		).
		AddRoute(router.NewRoute("/stats", http.MethodGet).Handle(getRedactStats)).
		AddRoute(router.NewRoute("/events", http.MethodGet).Handle(getRedactEvents)).
		// 脱敏范围（方案 × 渠道）：GET 看当前生效范围（含旧口径推导），POST 保存矩阵。
		// 与同组其他路由同一道门（Auth + AdminOnly），POST 另加 JSON 闸门。
		AddRoute(router.NewRoute("/scope", http.MethodGet).Handle(getRedactScope)).
		AddRoute(
			router.NewRoute("/scope", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(postRedactScope),
		).
		AddRoute(
			router.NewRoute("/events/clear", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(postRedactEventsClear),
		).
		AddRoute(
			router.NewRoute("/retention", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(postRedactRetention),
		)
}

// postRedactTest runs a synthetic sample through redaction and restoration:
// the request text is redacted with the given flags (empty = all detectors),
// then the redacted text is restored as if the model had echoed every
// placeholder back. The response shows both halves so the operator can see
// exactly what the upstream would receive and what the client would get back.
func postRedactTest(c *gin.Context) {
	var req redactTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if model.HasInvalidRedactFlag(req.Flags) {
		resp.Error(c, http.StatusBadRequest, "flags may only contain the detector letters H P S I B E G M (empty = all detectors)")
		return
	}
	// Cap the sample: the JS interpreter runs ~0.13MB/s, so an unbounded paste
	// would pin a CPU for minutes. 64KB is plenty for a verification sample.
	if len(req.Text) > 64*1024 {
		resp.Error(c, http.StatusBadRequest, "text too large for the test endpoint (max 64KB)")
		return
	}
	flags := model.NormalizeRedactFlags(req.Flags)

	engine, err := redact.NewEngine()
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	s, err := engine.NewSession(flags, "generic", false)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	defer s.Close()

	// Admin custom rules (manual words and regex patterns, the M detector) are part
	// of what a real request installs before its first scan, so the sample has to
	// see them too — otherwise the page verifies a detector set no channel uses.
	// A rejected stored config is the operator's to fix (400); anything else (a JS
	// compile failure, a closed session) is a server-side fault.
	if rerr := relay.ApplyRedactCustomRules(s, flags); rerr != nil {
		var configErr *relay.RedactCustomRulesConfigError
		if errors.As(rerr, &configErr) {
			resp.Error(c, http.StatusBadRequest, rerr.Error())
			return
		}
		resp.Error(c, http.StatusInternalServerError, rerr.Error())
		return
	}

	redacted, err := s.RedactText(req.Text)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	restored, err := s.RestoreText(redacted)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, redactTestResponse{
		Redacted: redacted,
		Restored: restored,
		Count:    s.Count(),
	})
}
