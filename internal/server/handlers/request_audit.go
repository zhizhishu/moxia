package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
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
		// next-1130 第 2 件：管理员按代 ID 单条解除（同用户同内容重发本地拦截）。
		// 与 /records 同一组（Auth + AdminOnly）：普通用户拿不到这个口子。
		AddRoute(
			router.NewRoute("/policy-blocks/:id", http.MethodDelete).
				Handle(releaseRequestAuditPolicyBlock),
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

// releaseRequestAuditPolicyBlock 管理员单条解除一条重发拦截（next-1130 第 2 件）。
//
// 语义：
//   - 按**代 ID**解除，只解掉当前仍在生效的那一代；已过期/已解除/未知 ID 都是幂等成功
//     （released=false），不报错——管理员重复点、拿旧记录里的 ID 点都不该变成 500；
//   - 旧代的 ID 不会删掉同指纹的新一代：解除后同样的内容可以再让上游判一次，判出来的
//     新代照样接着拦（见 requestaudit.PolicyReplayStore.Release）；
//   - 解除动作本身留一条 admin_release 记录（同一张审查记录表），管理员身份与结果都在
//     记录里，管理员视图能看出「谁在哪一代上点过解除」；
//   - 明文/原文一律不出现：解除只需要代 ID，正文与凭据不落这条记录。
func releaseRequestAuditPolicyBlock(c *gin.Context) {
	blockID := strings.TrimSpace(c.Param("id"))
	if blockID == "" {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	receipt, released := requestaudit.PolicyReplay.Release(blockID)
	adminID := middleware.CurrentUserID(c)
	if released {
		expires := receipt.ExpiresAt
		record := model.RequestAuditRecord{
			UserID:          receipt.UserID,
			APIKeyID:        receipt.APIKeyID,
			Verdict:         "released",
			CostState:       "platform",
			Reason:          "policy block released by administrator user " + strconv.Itoa(adminID),
			PolicyEvent:     model.PolicyEventAdminRelease,
			PolicyBlockID:   receipt.BlockID,
			PolicyExpiresAt: &expires,
			PolicyCategory:  receipt.Category,
			CreatedAt:       time.Now(),
		}
		if err := op.RequestAuditRecordCreate(c.Request.Context(), record); err != nil {
			// 解除已经生效（进程内那一代已经删掉），但留痕写不进去必须如实报错：
			// 管理员不该以为「点了解除且记了账」。不静默成功。
			resp.Error(c, http.StatusInternalServerError, err.Error())
			return
		}
	}
	resp.Success(c, gin.H{
		"policy_block_id": blockID,
		"released":        released,
	})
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
