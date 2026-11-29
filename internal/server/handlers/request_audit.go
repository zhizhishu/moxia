package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

// request_audit.go — 风控审查的拦截记录查询接口（next-1129 第 5 件补完）。
//
// 表 request_audit_records 与逐笔记账早就在（internal/relay/request_audit_hook.go
// 的 recordAuditRecord，见 model.RequestAuditRecord），缺的只是查询入口：
// 风控审查页的「拦截记录」块因此一直是空态。这里按日志列表的分页口径
// （page 从 1 起、page_size 默认 20 / 上限 100）补一个只读列表。
//
// 权限：管理端接口，Auth + AdminOnly（照 setting / log health 那一组）。
// 记录里带被拦下的请求原文（sample_text，用户 11-28 拍板原样存、不打码），
// 普通用户不该看到别人的正文，所以不给非管理员开任何口子——连"只看自己的"
// 都不开：key 归属的正文由日志页那条经过脱敏投影的路走。

func init() {
	router.NewGroupRouter("/api/v1/request-audit").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/records", http.MethodGet).
				Handle(listRequestAuditRecords),
		).
		AddRoute(
			router.NewRoute("/cost", http.MethodGet).
				Handle(requestAuditCost),
		)
}

// requestAuditRecordListResponse 是列表的对外形状。
// items 直接用 model.RequestAuditRecord 的 json tag，不在中间层再造一套字段名：
// 前端 RequestAuditRecord 类型就是照那张表写的，两套名字只会各漂各的。
type requestAuditRecordListResponse struct {
	Items []model.RequestAuditRecord `json:"items"`
	Total int64                      `json:"total"`
}

// listRequestAuditRecords 返回一页审查记录，按 created_at 倒序（新的在前）。
//
// query:
//
//	page       从 1 起；<1 按 1
//	page_size  默认 20，上限 100（越界回落默认，与 /api/v1/log/list 同口径）
//	api_key_id 可选，只看某一把 Key；空=全部，非法值直接 400（不静默当成"全部"）
func listRequestAuditRecords(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(op.RequestAuditRecordDefaultPageSize)))
	if pageSize < 1 || pageSize > op.RequestAuditRecordMaxPageSize {
		pageSize = op.RequestAuditRecordDefaultPageSize
	}

	filter := op.RequestAuditRecordListFilter{Page: page, PageSize: pageSize}
	if raw := strings.TrimSpace(c.Query("api_key_id")); raw != "" {
		apiKeyID, err := strconv.Atoi(raw)
		if err != nil || apiKeyID <= 0 {
			// 拼错的 key id 不能退化成"全部"：那会让人以为筛选生效了，看到的是全部记录。
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
		filter.APIKeyID = apiKeyID
	}

	records, total, err := op.RequestAuditRecordList(c.Request.Context(), filter)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	items := records
	if items == nil {
		// 空页返回 []，不返回 null：前端 Array 语义一致，不用到处判空。
		items = make([]model.RequestAuditRecord, 0)
	}
	resp.Success(c, requestAuditRecordListResponse{Items: items, Total: total})
}

// requestAuditCost 按天返回审查调用聚合（next-1130 第 3 笔的费用入口）。
// query: days 默认 7、上限 90。cost 恒 0——OpenAI 精确零费用、decisions 的
// 费用估算未实现（占位），接口只数真实调用数。
func requestAuditCost(c *gin.Context) {
	days, _ := strconv.Atoi(c.DefaultQuery("days", "7"))
	if days < 1 {
		days = 7
	}
	rows, err := op.RequestAuditCostByDay(c.Request.Context(), days)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	if rows == nil {
		rows = make([]op.RequestAuditCostDay, 0)
	}
	// cards 由同一组 rows 汇总（Fusion 18:01 合成口径：保留 legacy 的 cards 字段）。
	cards := struct {
		Calls        int64 `json:"calls"`
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
		Cost         int64 `json:"cost"`
		Blocked      int64 `json:"blocked"`
		Warned       int64 `json:"warned"`
	}{}
	for _, row := range rows {
		cards.Calls += row.Calls
		cards.InputTokens += row.InputTokens
		cards.OutputTokens += row.OutputTokens
		cards.Cost += row.Cost
		cards.Blocked += row.Blocked
		cards.Warned += row.Warned
	}
	resp.Success(c, gin.H{"rows": rows, "cards": cards})
}
