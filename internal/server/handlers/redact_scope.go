package handlers

// 脱敏范围（redact_scope 设置）的管理端读写。
//
// 背景：脱敏判据从「每个渠道自己开 redact_enabled」升级成「方案 × 渠道」矩阵，但旧口径
// 必须原样保留——设置值为空时运行时仍按渠道自己的 redact_enabled 判，GET 回的就是这份
// 推导视图（legacy_derived=true）。只有管理员显式保存过矩阵之后才按矩阵判。
//
// 两个口子都挂在既有的 /api/v1/redact 组里（Auth + AdminOnly），POST 另加 JSON 闸门，
// 与同组的脱敏审计/连通性测试同一道门。判定本身在 internal/op/redact_scope.go，这里只做
// HTTP 映射：归一失败 = 400（设置值一个字节都不动），其余 = 500（body 不带库内部细节）。

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/policyscope"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

// getRedactScope 读当前生效的脱敏范围。
//
// 设置值为空（出厂默认）/读不到/解析失败时回旧口径推导的视图：legacy_derived=true，
// channels 来自已开通 redact_enabled 的渠道，一条都没有就是 off。只有渠道清单本身读失败
// 才 500——否则前端会看到一份假的「什么都没开」。
func getRedactScope(c *gin.Context) {
	view, err := op.RedactScopeGet(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "failed to read the redact scope")
		return
	}
	resp.Success(c, view)
}

// postRedactScope 校验并保存一份脱敏范围。
//
// body 就是 policyscope.Scope 的七个字段（scope + 三个包含来源 + 三个负规则），字段名与
// 审查范围/提示词作用域共用一套。保存前归一：去零去负去重、六个切片一律落成 []，所以回写
// 的视图里不会有 null。legacy_derived 恒为 false——保存之后就是显式的矩阵，不再是从渠道
// 推导出来的。
//
// 模式不认识（含空串）或 body 不是合法 JSON 一律 400，设置值一个字节都不动。
func postRedactScope(c *gin.Context) {
	var in policyscope.Scope
	if err := c.ShouldBindJSON(&in); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	view, err := op.RedactScopeSave(c.Request.Context(), in)
	if err != nil {
		if errors.Is(err, policyscope.ErrInvalidScope) {
			resp.Error(c, http.StatusBadRequest, policyscope.ErrInvalidScope.Error())
			return
		}
		resp.Error(c, http.StatusInternalServerError, "failed to save the redact scope")
		return
	}
	resp.Success(c, view)
}
