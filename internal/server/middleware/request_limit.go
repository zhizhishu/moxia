package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// 「用户 × 方案 请求次数限制」的唯一闸门（next-1129b 第 2/3 件）。
//
// 口径（用户 2026-11-29 原话）：**N 分钟最多 M 次**，滑动窗口，按用户计数。
// 这不是渠道 RPM/TPM 那一层（balancer/channel_gate.go 一行都没动）：
//   - 渠道闸护的是上游额度，按「发往上游的尝试数」计；
//   - 这一层护的是下游调用方的调用次数，在**鉴权成功之后、渠道闸之前**判定，
//     超限回 429 + Retry-After，一次上游都不打，不熔断、不计渠道失败、不进救援。
//
// 三层配置，优先级 **用户例外 > 方案 > 全站默认**（解析见 resolveRequestLimit）：
//   1. users.request_limit_*（开关打开就无视方案与全站默认）；
//   2. access_plans.request_limit_requests / request_limit_success（0 = 跟随全站默认，
//      周期共用全站默认的 window_minutes）；
//   3. settings 的 user_request_limit JSON（model.RequestLimitConfig）。
//
// 计数桶（键）里只有 **(用户, 有效方案 ID)** 两项（报告 R10 口径）：
//   - 换 Key 不换方案 → 同一条窗口（同一个人多把 Key 在同一个方案上合计）；
//   - 同一个方案改名 / 换别名 / 渠道回退 → 还是同一个数值 plan ID，还是同一条窗口；
//   - 桶里**不**放「生效的是哪一层规则」：运维给方案加/减覆盖值只是改上限，不能顺手
//     给用户发一条新的满额窗口（R10「别加规则来源，否则改配置会额外给一份额度」）；
//   - 用户例外也按方案分桶（R18）：例外配置对这个人**每个方案桶**生效，不是把这个人
//     所有方案的流量揉进一条窗口；
//   - planID = 0 是固定的「无方案」桶，只给没有方案语义的端点用（见
//     requestLimitRouteSemanticsFor），用 全站默认 / 用户例外 限，不套路由默认方案（R9）。
//
// 每条 APIKeyAuth 路由的「方案语义」（报告 H3：桶里的方案必须是这条端点**实际用的**方案）：
//
//	选档（桶 = 解析出的方案 ID）
//	  POST /v1/chat/completions、/v1/responses、/v1/messages、/v1/embeddings、
//	  POST /v1/completions、/v1/edits、/v1/responses/compact、/v1/audio/*、/v1/tts、
//	  POST /v1/stt、/v1/moderations、/v1/rerank、/v1/systemone、/v1/decisions（raw 族）、
//	  POST /v1beta/models/{model}:generateContent（Gemini 真实推理）、
//	  POST /v1/images/{generations,edits,variations}[…/async]、POST /v1/videos[…]、
//	  POST /mj/submit/*、POST /mj/insight-face/swap、
//	  POST /v1/tasks/{kind}（委托给上面这些原生提交）、POST /v1/video/generations（new-api 视频提交别名）、
//	  GET /v1/realtime（xAI 实时语音 WebSocket）
//	  → 这些入口都经 relay.selectRouteGroup 选路；方案解析**只做一次**，授权、计数、
//	    实际处理共用（中间件解析后写进上下文，relay 只读，见 AccessPlanResolutionOf）。
//	    解析失败（裸 header / 非法方案 / 临时渠道）**不计数、不发 429**：沿用该端点自己的
//	    403/400（relay 选路失败），否则错的方案头会先吃掉一个名额把端点原有的权限错误盖掉。
//
//	无方案桶（固定 planID = 0，不解析方案头）
//	  GET /v1/models[/:id]、GET /v1beta/models*                模型清单/详情（R9）
//	  /api/*                                                   控制台 Key 自助接口（R9）
//	  GET /v1/tasks[/:id]、GET /v1/videos*、GET /v1/video/*、
//	  GET /v1/images/tasks/:id、GET /mj/task/*、
//	  POST /mj/task/list-by-condition                          按任务归属查，不选档
//	  /v1/images/batches*（含提交）                            见下
//	  POST /v1/messages/count_tokens                           本地 tiktoken 估算，零上游
//
// MJ 的「绑定原任务的后续动作」（放大 / 变换 / 弹窗 / 自定义 id / 带 taskId 的视频）
// 也落在**无方案桶**（Fusion 预审 H3 返工）：POST /mj/submit/{change,simple-change,modal,action}、
// POST /mj/submit/video（正文带 taskId 时）、以及 POST /v1/tasks/{midjourney|mj}?mode= 同一套模式。
// 这些请求按任务归属钉回原任务的渠道（relay.midjourneySubmitPinned），**完全不重新选档**，
// 所以桶必须按实际分支算：解析方案头只会把「没选档的请求」记进方案桶；更糟的是解析失败时
// 会落进「不计数」分支，那条路径又不会被 relay 的选路拒绝 —— 于是一次有上游调用、有任务
// 登记的真实提交可以完全绕过限速。桶满了就该零上游调用、零新任务（见文件尾的识别函数）。
//
// 批量图片为什么是「无方案」：batchimage 包按**全局**渠道选渠（op.ChannelList →
// SelectChannel），既不读方案头、也不按方案过滤渠道。所以方案级上限**不覆盖**批量提交，
// 这一族（含提交）明确用固定无方案桶（全站默认 / 用户例外）计数。要让它兑现方案上限，
// 前提是 batchimage 真的按方案选渠（档位包的渠道隔离），不在限速层假装。
//
// 「无方案」的那几条**仍然受**这道闸（R5：模型清单、控制台自助、任务查询都纳入口径），
// 只是不进方案桶。
//
// 为什么放在中间件而不在 relay 主链：所有走出站转发的入口（chat/responses/messages/
// gemini、图片、视频、MJ、统一任务、实时语音、raw 协议）都挂在 APIKeyAuth 上，
// 挂在主链里只能覆盖 chat 一条路（SWE-2 高危 H1）。中间件是唯一一处「所有出口都过」的位置。
//
// 记录与可观测：
//   - 超限当场落一条请求日志（request_endpoint + error_code=request_limited，
//     error_strategy 带 billable=false;stats_counted=false），运营在日志页看得见；
//   - 被拒的请求**不消耗额度、不进渠道闸/裁判/救援/上游**：闸门在 APIKeyAuth 成功出口、
//     c.Next() 之前（报告 R1）——鉴权/访客限制/额度与 Key 预留/端点权限的既有失败顺序
//     一个字不改，已经占下的在途预留由那几个既有 defer 原样释放（报告 R3）；
//   - 失败请求不计「成功数」窗口（防刷失败消耗）：只有明确成功的请求才记一笔成功。
//
// 成功数的口径（M1，next-1130）：
//   - 成功位**准入即预留**：同一把互斥锁里清过期 → 看「已完成数 + 在途数」与总请求数 →
//     两项都过才写总量标记、在途位 +1。改前只「看」已完成数、在途一律放行，于是 10 个并发
//     请求能一起挤过 1 个成功名额；现在第 N+1 个在途请求当场 429。
//   - 结算一次：准入时先注册「按未完成归还」，handler 返回时结算 —— **WebSocket 与流式**
//     端点由 relay 的终态记账（internal/relay 的 metrics.Save）报明确的成功／失败，没有
//     明确终态就退回「最终 HTTP 状态 < 400」；流的 200 头、WebSocket 的 101 头一律不算成功
//     （见 RequestLimitSettleTerminal）。兜底那一层先看客户端还在不在：请求上下文已取消
//     （客户端中途断开）就按未完成归还，哪怕状态码写着 200（那可能是 gin 的默认 200）。
//   - 成功 = 释放在途位 + 按**完成时刻**记一笔进滑窗；失败／取消／panic = 只释放在途位；
//     重复结算幂等；总量标记在准入之后不退（总请求数就是「来过几次」）。
//   - 在途位不属于任何窗口：运行中改窗口／上限不会抹掉在途状态，结算用的是准入时那条桶，
//     时间戳在锁内取，并发下不会出现乱序记账。

const (
	// requestLimitCode 是 429 的错误码（客户端与日志共用）。
	requestLimitCode = "request_limited"

	// requestLimitSucceededMaxStatus 是「这次算成功」的上界：< 400 视为成功。
	// 它是**兜底**口径（没有明确终态的普通请求），不是流的口径：流/实时会话的 200/101 头
	// 不算成功 —— relay 的终态记账会先结算（见 RequestLimitSettleTerminal）。
	requestLimitSucceededMaxStatus = 400

	// requestLimitMaxBuckets 是每张表（请求数窗口 / 成功数窗口）的桶数上限。
	// 报告 R12：「进程内滑窗需要上限和过期桶清理」。到顶后按「最久没动」淘汰，见 evictLocked。
	requestLimitMaxBuckets = 20000

	// requestLimitPurgeInterval 是「扫一遍空桶」的最小间隔：清理是顺带的，不必每个请求
	// 都全表扫一遍；真正的判定仍在每次 admit 的 O(窗口内笔数) 上。
	requestLimitPurgeInterval = time.Minute
)

// requestLimitNow 是时钟缝：测试把窗口拨过去（不必真等 N 分钟）。生产就是 time.Now。
var requestLimitNow = time.Now

// requestLimitLayer 是一次请求最终生效的那一层配置。
//
// 它只决定「上限是多少、窗口多长、层名叫什么」，**不进计数桶**：桶的身份是
// (用户, 有效方案 ID)，见文件头（报告 R10）。
type requestLimitLayer struct {
	// label 是 429 body 与请求日志里给人看的层名。
	label string
	// windowMinutes 是这一层生效的周期（分钟）。方案层与全站默认共用全站默认周期。
	windowMinutes int
	// maxRequests / maxSuccess 是生效的两个上限，0 = 这一项不限。
	maxRequests int
	maxSuccess  int
}

// unlimited 报告这一层是否等于「什么都不限」：闸门因此连时钟都不读、一个表项都不建。
func (l requestLimitLayer) unlimited() bool {
	return l.windowMinutes <= 0 || (l.maxRequests <= 0 && l.maxSuccess <= 0)
}

func (l requestLimitLayer) window() time.Duration {
	return time.Duration(l.windowMinutes) * time.Minute
}

// requestLimitSettingCache 缓存「上一次解析过的 settings 原文 → 配置」：这条路径每个转发
// 请求都会走，命中率是 100%（设置一变原文就变），没必要每请求都 JSON 解一遍。
var requestLimitSettingCache struct {
	mu    sync.Mutex
	raw   string
	cfg   model.RequestLimitConfig
	err   error
	valid bool
}

// parseRequestLimitSetting 解析 settings 里的 user_request_limit（按原文缓存结果）。
func parseRequestLimitSetting(raw string) (model.RequestLimitConfig, error) {
	requestLimitSettingCache.mu.Lock()
	defer requestLimitSettingCache.mu.Unlock()
	if requestLimitSettingCache.valid && requestLimitSettingCache.raw == raw {
		return requestLimitSettingCache.cfg, requestLimitSettingCache.err
	}
	cfg, err := model.ParseRequestLimitConfig(raw)
	requestLimitSettingCache.raw = raw
	requestLimitSettingCache.cfg = cfg
	requestLimitSettingCache.err = err
	requestLimitSettingCache.valid = true
	return cfg, err
}

// resolveRequestLimit 按 **用户例外 > 方案 > 全站默认** 解析这次请求生效的那一层，
// 同时给出这次请求的计数桶（有效方案 ID，0 = 无方案桶）。
//
// 返回值 countable = false 表示「这次请求**不计数**」（既不占名额、也不发 429）：
//  1. 整层没启用，或全站默认读不出来（设置键缺失/JSON 坏了）——一个读配置的抖动
//     不该变成「所有请求 429」；
//  2. 这条路由选档，但方案解析失败（裸 header / 非法方案 / 临时渠道）：报告 H3 合并
//     条件 5 —— 沿用该端点自己的拒绝语义（relay.selectRouteGroup 回它自己的 403/400），
//     绝不能先拿一个「无方案」名额换成一个 429，把端点原本的权限错误盖掉。
func resolveRequestLimit(c *gin.Context, owner model.User, plan *model.AccessPlan, planErr error) (requestLimitLayer, int, bool) {
	raw, err := op.SettingGetString(model.SettingKeyUserRequestLimit)
	if err != nil {
		return requestLimitLayer{}, 0, false
	}
	global, err := parseRequestLimitSetting(raw)
	if err != nil {
		log.Warnf("request limit: invalid setting %s, treated as disabled: %v", model.SettingKeyUserRequestLimit, err)
		return requestLimitLayer{}, 0, false
	}
	// 选档失败：不计数、不发 429，沿用端点自己的 403/400（报告 H3 合并条件 5）。
	if planErr != nil {
		return requestLimitLayer{}, 0, false
	}
	// 整层关着（出厂值就是关的）：不计数。但选档已在调用方做过一次 —— 计数开关不是授权开关，
	// 快照照旧交给下游（见 admitRequestLimit）。
	if !global.Enabled {
		return requestLimitLayer{}, 0, false
	}
	// 桶只认 (实际主人, 有效方案 ID)（报告 R10/R18）：换 Key 不换方案 = 同一条窗口；
	// 切档 = 进目标 ID 的桶；旧数据按窗口自然退场。方案对象由调用方传入，这里不再解第二遍。
	planID := 0
	if plan != nil && plan.ID > 0 {
		planID = plan.ID
	}
	globalWindow := global.WindowMinutes
	if globalWindow < model.RequestLimitMinWindowMinutes {
		// 开关打开却没有合法周期（只可能来自直接改库）：按最小周期兜底，不静默变成「不限」。
		globalWindow = model.RequestLimitMinWindowMinutes
	}

	// 1) 单用户例外：开关打开就无视方案与全站默认。周期没填（0）时回退到全站默认周期。
	if owner.RequestLimitEnabled {
		windowMinutes := owner.RequestLimitWindowMinutes
		if windowMinutes < model.RequestLimitMinWindowMinutes {
			windowMinutes = globalWindow
		}
		return requestLimitLayer{
			label:         "user exception",
			windowMinutes: windowMinutes,
			maxRequests:   owner.RequestLimitRequests,
			maxSuccess:    owner.RequestLimitSuccess,
		}, planID, true
	}

	// 2) 方案覆盖：0 = 这一项跟随全站默认；两项都是 0 = 这一层没做覆盖，落到全站默认。
	if plan != nil && plan.ID > 0 {
		override := model.RequestLimitLayerCounts{Requests: plan.RequestLimitRequests, Success: plan.RequestLimitSuccess}
		if override.Overrides() {
			layer := requestLimitLayer{
				label:         "plan " + plan.DisplayName,
				windowMinutes: globalWindow,
				maxRequests:   override.Requests,
				maxSuccess:    override.Success,
			}
			if layer.maxRequests <= 0 {
				layer.maxRequests = global.MaxRequests
			}
			if layer.maxSuccess <= 0 {
				layer.maxSuccess = global.MaxSuccess
			}
			return layer, planID, true
		}
	}

	// 3) 全站默认。
	return requestLimitLayer{
		label:         "site default",
		windowMinutes: globalWindow,
		maxRequests:   global.MaxRequests,
		maxSuccess:    global.MaxSuccess,
	}, planID, true
}

// requestLimitAccessPlanContextKey 存这次请求的**唯一一次**方案解析结果（报告 H3 合并条件 2）。
// 由 admitRequestLimit 在 APIKeyAuth 出口写一次（只在选档路由上写），relay.selectRouteGroup
// 只读（见 middleware.AccessPlanResolutionOf），不自己再解一遍——两边解两次就可能解出两个
// 不同的方案（缓存/绑定在两次调用之间变了），限速和实际选路于是各按一套方案走。
const requestLimitAccessPlanContextKey = "request_limit_access_plan"

// AccessPlanResolution 是一次方案解析的结果：Plan 与 Err 只会有一个有意义。
// ok = false（AccessPlanResolutionOf）表示这次请求**没有走鉴权出口的方案解析**
// （无方案语义的端点，或请求在鉴权前就被拒了），调用方按原样自己解析。
type AccessPlanResolution struct {
	// APIKeyID 是解析时用的 Key：拿到别人的解析结果就重新解析（防串用）。
	APIKeyID int
	// OwnerID 是**实际主人**（访客 Key 也是它真正的主人），计数桶的身份就用它。
	OwnerID int
	// PlanID 是稳定方案 ID（0 = 无方案桶）：切档换的就是这个数字，改名 / 换别名不换桶。
	PlanID int
	Plan   *model.AccessPlan
	Err    error
}

// AccessPlanResolutionOf 只读地取 APIKeyAuth 出口那次方案解析的结果（报告 H3）。
func AccessPlanResolutionOf(c *gin.Context) (AccessPlanResolution, bool) {
	if c == nil {
		return AccessPlanResolution{}, false
	}
	value, ok := c.Get(requestLimitAccessPlanContextKey)
	if !ok {
		return AccessPlanResolution{}, false
	}
	resolution, ok := value.(AccessPlanResolution)
	return resolution, ok
}

// requestLimitResolvePlanForRoute 按路由语义解析方案：只有选档路由才读方案头、调
// op.AccessPlanSelectStrict（与 relay.selectRouteGroup 同源：Key 绑定的主档 +
// X-Octopus-Plan / 旧 X-Octopus-Group 头点名）。无方案语义的路由返回 (nil, nil)：
// 固定落「无方案」桶，方案头在那些路由上没有语义，也不能拿它造桶（报告 R8/H3）。
//
// 这里用**严格**选档而不是 op.AccessPlanSelect：请求的档不可用时（档被停用、主档待配置）
// 必须报错、让 relay 回 403，绝不能让站点默认档顶替一把档位化 Key 的请求。两边用同一个
// 函数解析，限速计桶与实际选路拿到的才始终是同一档。
//
// 解析结果（含失败）写给同一请求的 relay 处理路径：解析失败不抢错误码，让 relay 自己回
// 403/400（报告 R8「解析失败沿该路径既有语义拒绝」）。
func requestLimitResolvePlanForRoute(c *gin.Context, apiKeyID, ownerID int) (*model.AccessPlan, error) {
	if c == nil || c.Request == nil {
		return nil, nil
	}
	if requestLimitRouteSemanticsFor(c.Request.Method, c.Request.URL.Path) != requestLimitRoutePlan {
		return nil, nil
	}
	if requestLimitMidjourneyBoundSubmit(c) {
		// 报告 H3（Fusion 预审返工）：MJ 里绑定原任务的后续动作钉回原任务的渠道，**不重新
		// 选档** —— 固定落无方案桶，与上面那些「无方案语义」的路由同一口径。这段必须在
		// 解析方案之前返回：钉扎路径根本不解析方案，方案解析失败也就不会让 relay 回 403，
		// 一旦按「解析失败不计数」放过去，它既不受限速约束、又照发上游并登记新任务。
		return nil, nil
	}
	plan, err := op.AccessPlanSelectStrict(apiKeyID, requestLimitHeaderPlan(c), c.Request.Context())
	planID := 0
	if plan != nil {
		planID = plan.ID
	}
	c.Set(requestLimitAccessPlanContextKey, AccessPlanResolution{
		APIKeyID: apiKeyID,
		OwnerID:  ownerID,
		PlanID:   planID,
		Plan:     plan,
		Err:      err,
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// requestLimitHeaderPlan 与 relay.accessPlanHeader 同口径（同一组头名的同一个优先级）。
func requestLimitHeaderPlan(c *gin.Context) string {
	if value := strings.TrimSpace(c.GetHeader("X-Octopus-Plan")); value != "" {
		return value
	}
	return strings.TrimSpace(c.GetHeader("X-Octopus-Group"))
}

// ---- MJ 绑定原任务的后续动作（报告 H3 返工） ----
//
// 下面这组名字与 relay 的 MidjourneyMode* / resolveTaskSubmitTarget 是同一组字面量：
// middleware 不能反向依赖 relay（relay 已经依赖本包），只能逐字对齐；两边不分叉由
// internal/relay 的端到端用例（TestRequestLimitMidjourneyBoundSubmitUsesTheNoPlanBucket）
// 与 internal/server/middleware 的分类用例同时钉住。
const (
	requestLimitMidjourneyModeImagine      = "imagine"
	requestLimitMidjourneyModeChange       = "change"
	requestLimitMidjourneyModeSimpleChange = "simple-change"
	requestLimitMidjourneyModeModal        = "modal"
	requestLimitMidjourneyModeAction       = "action"
	requestLimitMidjourneyModeVideo        = "video"
)

// requestLimitMidjourneyModeBindsTask：这些模式的正文里**必须**带原任务 id（relay 侧
// planMidjourneySubmit 会以 task_id_is_required 拒掉没有 taskId 的请求），所以它们 100%
// 是绑定原任务的后续动作 —— 不需要看正文就能定桶。
var requestLimitMidjourneyModeBindsTask = map[string]bool{
	requestLimitMidjourneyModeChange:       true,
	requestLimitMidjourneyModeSimpleChange: true,
	requestLimitMidjourneyModeModal:        true,
	requestLimitMidjourneyModeAction:       true,
}

// requestLimitMidjourneyPeekMax 是限速层为了在正文里找 taskId 而缓冲的上限。超过这个
// 体积的正文不整份解析（按「可能绑原任务」的保守口径计桶，见下）。
const requestLimitMidjourneyPeekMax = 4 << 20

// requestLimitMidjourneyBoundSubmit 判定这次提交是不是「绑定原任务的后续动作」。
//
// 这类请求走 relay.midjourneySubmitPinned：按任务归属钉回原任务的渠道与 key，**不调
// selectRouteGroup、不重新选档**（new-api RelayMidjourneySubmit 同口径），所以它们的
// 计数桶必须是固定的无方案桶：
//   - 方案头/方案解析对它们没有语义；
//   - 方案解析失败的「不计数」分支在这里是漏洞：钉扎路径不会被选路拒绝，请求照样发上游、
//     照样登记新任务，于是桶满也挡不住它（H3 返工要修的就是这条）。
func requestLimitMidjourneyBoundSubmit(c *gin.Context) bool {
	mode, ok := requestLimitMidjourneySubmitMode(c)
	if !ok {
		return false
	}
	if requestLimitMidjourneyModeBindsTask[mode] {
		return true
	}
	if mode != requestLimitMidjourneyModeVideo {
		return false
	}
	// video 既可以凭空生成，也可以从一张已有任务的图出发（带 taskId）：只有正文说明
	// 这一次走哪条分支（relay 侧 planMidjourneySubmit 同样按 taskId 分流）。
	return requestLimitMidjourneyBodyBindsTask(c)
}

// requestLimitMidjourneySubmitMode 取出这条 POST 对应的 MJ 提交模式：
//   - POST /mj/submit/<mode>、POST /mj/insight-face/swap（swap-face）；
//   - POST /v1/tasks/{midjourney|mj}?mode=<mode>（缺省 imagine，与 relay.resolveTaskSubmitTarget
//     一致）—— 统一任务入口与 /mj/submit/* 走的是同一个处理器，也就是同一条缺陷链。
//
// ok = false：这条路径不是 MJ 提交（/v1/tasks/video|image 等是真选档的提交）。
func requestLimitMidjourneySubmitMode(c *gin.Context) (string, bool) {
	if c == nil || c.Request == nil || c.Request.URL == nil || c.Request.Method != http.MethodPost {
		return "", false
	}
	cleaned := path.Clean("/" + strings.TrimSpace(c.Request.URL.Path))
	if cleaned == "/mj/insight-face/swap" {
		return "swap-face", true
	}
	if rest, cut := strings.CutPrefix(cleaned, "/mj/submit/"); cut {
		if rest == "" || strings.Contains(rest, "/") {
			return "", false
		}
		return strings.ToLower(rest), true
	}
	if rest, cut := strings.CutPrefix(cleaned, "/v1/tasks/"); cut {
		if rest == "" || strings.Contains(rest, "/") {
			return "", false
		}
		switch strings.ToLower(rest) {
		case "midjourney", "mj":
			mode := strings.ToLower(strings.TrimSpace(c.Query("mode")))
			if mode == "" {
				mode = requestLimitMidjourneyModeImagine
			}
			return mode, true
		}
	}
	return "", false
}

// requestLimitMidjourneyBodyBindsTask 只读地看一眼 JSON 请求体里有没有 taskId。
//
// 读过的字节一个不丢地交还给下游（requestLimitReplayBody），限速层只看不修改请求体；
// 只有 video 这一个模式会走到这里，不是热路径的一部分。
// RequestLimitMidjourneyPayloadContextKey 存限速层已经解析好的 MJ 提交正文（Fusion
// 三轮高危 1：中间件和 handler 只准共用这一次解析，接受输入完全一致）。
const RequestLimitMidjourneyPayloadContextKey = "request_limit_mj_payload"

func requestLimitMidjourneyBodyBindsTask(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.Body == nil || c.Request.ContentLength == 0 {
		return false
	}
	peek, err := io.ReadAll(io.LimitReader(c.Request.Body, requestLimitMidjourneyPeekMax+1))
	c.Request.Body = &requestLimitReplayBody{prefix: peek, body: c.Request.Body}
	if err != nil {
		return false
	}
	if len(peek) > requestLimitMidjourneyPeekMax {
		// 正文大到读不完：按「可能绑原任务」计桶。宁可让它跟全站默认那一层算（依然受
		// 限速约束），也不能让它从限速层溜过去。
		return true
	}
	// 与 relay 侧 handler 同一把尺子：UseNumber 解 map、taskId 只认字符串（mjString
	// 口径）。struct 解码的键大小写不敏感/类型 coercion 差异曾经是两边判不同分支
	// 的根源——解出的 payload 存进 context，handler 直接复用不再二次解析。
	var payload map[string]any
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(peek)))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return false
	}
	c.Set(RequestLimitMidjourneyPayloadContextKey, payload)
	taskID, _ := payload["taskId"].(string)
	return strings.TrimSpace(taskID) != ""
}

// requestLimitReplayBody 把「已经被限速层读过一段」的请求体原样交还给下游：Read 先回放
// 已读的字节，再接着读原始流；Close 关的是原始流本身（不能像 io.NopCloser 那样把
// bodycache 的 defer Close 变成空操作）。
type requestLimitReplayBody struct {
	prefix []byte
	body   io.ReadCloser
}

func (b *requestLimitReplayBody) Read(p []byte) (int, error) {
	if len(b.prefix) > 0 {
		n := copy(p, b.prefix)
		b.prefix = b.prefix[n:]
		return n, nil
	}
	return b.body.Read(p)
}

func (b *requestLimitReplayBody) Close() error { return b.body.Close() }

// requestLimitCounterKey 是计数桶：**(用户, 有效方案 ID)**。同一用户换方案 = 另一条窗口；
// 换 Key 但方案没变 = 同一条窗口（用户 02:49「按用户计数」）。planID = 0 = 无方案桶。
type requestLimitCounterKey struct {
	userID int
	planID int
}

// requestLimitWindow 是一个计数桶的滑动窗口记账：marks 按时间单调追加，
// prune 从头部摘掉滑出窗口的记录（与 balancer channelGate.rpmWindow 同一形状）。
//
// window / lastTouch 只为「过期桶清理 + 表满淘汰」服务（报告 R12），不参与判定。
//
// 生效窗口（报告 R14「扩大 N 时需定义可回看的历史上限或明确生效窗口」）：prune 只按
// **当前**周期裁剪，所以把 N 调大后，旧周期下已经被摘掉的记账不会回来 ——— 扩大的窗口
// 只对「改动之后仍在内存里的记账」生效。这里选的是 R14 的「明确生效窗口」分支：
// 「保留更长历史」要把每桶记账按最长周期（24h）留一遍，内存放大上千倍，不划算。
type requestLimitWindow struct {
	marks     []int64 // unix nano
	lastTouch int64   // 最近一次判定/记账的时间
	window    time.Duration
	// inFlight 是已经准入、还没结算的成功位（M1）。它不参与「已完成数」的滑窗，但参与准入
	// 判定（已完成数 + 在途数 >= 上限就拒）；结算在锁内 -1，成功才补一笔 marks。
	// 只有成功数表会用这个字段；请求数表的 inFlight 恒为 0。
	inFlight int
}

func (w *requestLimitWindow) prune(cutoff int64) {
	trim := 0
	for trim < len(w.marks) && w.marks[trim] <= cutoff {
		trim++
	}
	if trim > 0 {
		w.marks = append([]int64(nil), w.marks[trim:]...)
	}
}

// retryAfter 返回「要等到哪一笔滑出去才够数」：滚动窗口没有固定重置点，只能按记账时刻算。
//
// 不能只看最早那一笔：上限被调低时（例如窗口里已有 10 笔、limit 从 10 改成 2），
// 最早一笔滑出后还剩 9 笔，客户端按那个秒数重试仍然 429（报告 R13）。
// 要让窗口里剩下 < limit 笔，必须等到第 len(marks)-limit+1 早的那笔滑出去。
// 至少 1 秒。
func (w *requestLimitWindow) retryAfter(now int64, window time.Duration, limit int) time.Duration {
	if len(w.marks) == 0 {
		return time.Second
	}
	index := len(w.marks) - limit
	if index < 0 {
		index = 0
	}
	if index >= len(w.marks) {
		index = len(w.marks) - 1
	}
	wait := time.Duration(w.marks[index] + int64(window) - now)
	if wait < time.Second {
		return time.Second
	}
	return wait
}

// requestLimitDecision 是一次判定的结果（拒绝时带 current/limit/retryAfter 供 429 与日志用）。
type requestLimitDecision struct {
	allowed    bool
	current    int
	limit      int
	retryAfter time.Duration
	// kind 是「哪一档」挡的：requests = 请求数，success = 成功数（已完成数到上限），
	// success_in_flight = 成功位在途占满，success_capacity = 成功表满且无可回收空桶。
	kind string
}

const (
	requestLimitKindRequests = "requests"
	requestLimitKindSuccess  = "success"
	// requestLimitKindSuccessInFlight：成功位的**在途**占满了（已完成数还没到上限）。
	// 腾位靠某个在途请求结算，不是等某一笔滑窗记账到期，所以 Retry-After 用短值。
	requestLimitKindSuccessInFlight = "success_in_flight"
	// requestLimitKindSuccessCapacity：成功表满、且没有「过期且无在途」的桶可回收。
	// 只拒「需要新建成功桶」的这次准入，已有桶的硬上限不动（计划口径）。
	requestLimitKindSuccessCapacity = "success_capacity"
)

// requestLimitLimiter 是进程内的全部窗口：请求数窗口与成功数窗口各一张表。
//
// 只给真的配了 >0 上限的 (用户, 有效方案) 建表项：不限的请求一个字节都不占。
// 单进程内存 = 单实例部署的硬上限（与渠道闸同构）：重启清空、多副本不合计，
// 上限按副本数放大——这是本项目既有的架构口径，不在这里另起一套 Redis（报告 R12）。
type requestLimitLimiter struct {
	mu        sync.Mutex
	requests  map[requestLimitCounterKey]*requestLimitWindow
	success   map[requestLimitCounterKey]*requestLimitWindow
	lastPurge int64
}

// requestLimitTable 选哪一张表（两张表的清理/淘汰/建桶逻辑完全一样）。
type requestLimitTable int

const (
	requestLimitTableRequests requestLimitTable = iota
	requestLimitTableSuccess
)

func newRequestLimitLimiter() *requestLimitLimiter {
	return &requestLimitLimiter{
		requests: make(map[requestLimitCounterKey]*requestLimitWindow),
		success:  make(map[requestLimitCounterKey]*requestLimitWindow),
	}
}

// tableOf 返回指定表的引用（建桶/淘汰需要能写回 map 本身）。调用方必须已持有 l.mu。
func (l *requestLimitLimiter) tableOf(which requestLimitTable) *map[requestLimitCounterKey]*requestLimitWindow {
	if which == requestLimitTableSuccess {
		return &l.success
	}
	return &l.requests
}

// bucketLocked 取/建一个桶。建之前做两件事（报告 R12）：过期的空桶清理、表满时按最久没动淘汰。
// 调用方必须已持有 l.mu。
func (l *requestLimitLimiter) bucketLocked(which requestLimitTable, key requestLimitCounterKey, window time.Duration, nowNano int64) *requestLimitWindow {
	table := l.tableOf(which)
	if *table == nil {
		*table = make(map[requestLimitCounterKey]*requestLimitWindow)
	}
	if entry := (*table)[key]; entry != nil {
		entry.window = window
		entry.lastTouch = nowNano
		return entry
	}
	l.purgeLocked(nowNano)
	for len(*table) >= requestLimitMaxBuckets {
		l.evictOldestLocked(table)
	}
	entry := &requestLimitWindow{window: window, lastTouch: nowNano}
	(*table)[key] = entry
	return entry
}

// purgeLocked 每 requestLimitPurgeInterval 扫一遍两张表，把「窗口里一笔都不剩」的桶删掉：
// 进程内表不能无限长（报告 R12）。删的是空桶，不会给任何人多算或者少算一笔额度。
//
// 成功表多一条限制（M1）：**在途位没结算的桶不能回收** —— 在途位是账，桶被删掉之后结算
// 就无处可落（既不能凭空造桶，也不该记负数），所以只回收「过期且无在途」的桶。
func (l *requestLimitLimiter) purgeLocked(nowNano int64) {
	if nowNano-l.lastPurge < int64(requestLimitPurgeInterval) {
		return
	}
	l.lastPurge = nowNano
	for _, which := range []requestLimitTable{requestLimitTableRequests, requestLimitTableSuccess} {
		table := l.tableOf(which)
		for key, entry := range *table {
			window := entry.window
			if window <= 0 {
				window = time.Minute
			}
			entry.prune(nowNano - int64(window))
			if which == requestLimitTableSuccess && entry.inFlight > 0 {
				// 有在途位：记账空了也不能删（结算还要落在它上面）。
				continue
			}
			if len(entry.marks) == 0 {
				delete(*table, key)
			}
		}
	}
}

// successBucketLocked 取/建一个成功数桶。调用方必须已持有 l.mu。
//
// 与 bucketLocked 的差别只有两条（M1 计划口径）：
//   - 回收只处理「过期且无在途」的桶（见 reclaimIdleSuccessLocked）；
//   - 表满且没有可回收的空桶时**拒绝**这次准入（ok=false），而不是淘汰某个仍然活着的
//     桶 —— 成功表的硬上限不靠牺牲别人的额度来维持。
func (l *requestLimitLimiter) successBucketLocked(key requestLimitCounterKey, window time.Duration, nowNano int64) (*requestLimitWindow, bool) {
	if l.success == nil {
		l.success = make(map[requestLimitCounterKey]*requestLimitWindow)
	}
	if entry := l.success[key]; entry != nil {
		entry.window = window
		entry.lastTouch = nowNano
		return entry, true
	}
	l.reclaimIdleSuccessLocked(nowNano)
	if len(l.success) >= requestLimitMaxBuckets {
		return nil, false
	}
	entry := &requestLimitWindow{window: window, lastTouch: nowNano}
	l.success[key] = entry
	return entry, true
}

// reclaimIdleSuccessLocked 回收成功表里「过期且无在途」的桶（新建桶前的最后一步）。
// 与 purgeLocked 的区别：不受扫描间隔限制，也不碰有在途位的桶。
func (l *requestLimitLimiter) reclaimIdleSuccessLocked(nowNano int64) {
	for key, entry := range l.success {
		if entry.inFlight > 0 {
			continue
		}
		window := entry.window
		if window <= 0 {
			window = time.Minute
		}
		entry.prune(nowNano - int64(window))
		if len(entry.marks) == 0 {
			delete(l.success, key)
		}
	}
}

// evictOldestLocked 在表满时淘汰「最久没动」的那个桶。
//
// 为什么是 fail-open 而不是拒绝：表满就 429 全站，比「被淘汰的那个桶从头计数
// （最多多给一个窗口的额度）」糟糕得多；上限够大（requestLimitMaxBuckets），
// 真遇到时只会发生在早已不活跃的用户身上。
func (l *requestLimitLimiter) evictOldestLocked(table *map[requestLimitCounterKey]*requestLimitWindow) {
	var oldestKey requestLimitCounterKey
	var oldest int64
	found := false
	for key, entry := range *table {
		if !found || entry.lastTouch < oldest {
			oldestKey, oldest, found = key, entry.lastTouch, true
		}
	}
	if !found {
		return
	}
	delete(*table, oldestKey)
}

// requestLimitSuccessSlot 是一次「成功位」的在途预留（M1）。
//
// 准入时在锁内 inFlight+1 得到它，结算时（且只结算一次）在锁内 inFlight-1；成功才按
// 完成时刻补一笔进滑窗。它被同时挂在 gin 上下文与请求上下文上（见 admitRequestLimit），
// 所以 relay 的终态记账（只有 ctx、没有 gin.Context）也能拿它结算。
type requestLimitSuccessSlot struct {
	limiter *requestLimitLimiter
	key     requestLimitCounterKey
	// settled 只在 limiter.mu 内读写：「结算只能生效一次」这个判断必须在同一把锁里做，
	// 否则两个结算路径（终态记账 + handler 返回时的兜底）会各记一笔。
	settled bool
}

// settle 结算这一笔预留：success=true 才占成功数名额，失败/取消/panic 只归还在途位。
func (s *requestLimitSuccessSlot) settle(success bool) {
	if s == nil || s.limiter == nil {
		return
	}
	s.limiter.settleSuccess(s, success)
}

// admit 在同一把锁里做完「清窗 → 数数 → 判定 → 记账」：
//
//  1. 清过期（两张表）；
//  2. 成功位：已完成数 >= 上限 → 拒（Retry-After 算到窗口腾位）；
//     已完成数 + 在途数 >= 上限 → 拒（在途占满，短 Retry-After）；
//  3. 总请求数：窗口里已有 >= 上限 笔 → 拒；
//  4. 两项都过才写：总量标记 +1、成功在途位 +1（成功表满且无可回收空桶时拒，不写总量）。
//
// 被拒的请求**不**记账（否则一直重试的客户端会把窗口永远撑满，越重试越出不来）；
// 总量那一项拒绝了也不留成功预留（先判定、后写入）。
//
// 时间在锁内取（不走调用者的 now 参数），并发下「谁先记账」与「谁的时间戳更早」一定同序：
// 成功滑窗的 marks 因此始终单调递增，prune/retryAfter 的下标算法才成立。
func (l *requestLimitLimiter) admit(key requestLimitCounterKey, maxRequests int, maxSuccess int, window time.Duration) (requestLimitDecision, *requestLimitSuccessSlot) {
	if l == nil {
		return requestLimitDecision{allowed: true}, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	nowNano := requestLimitNow().UnixNano()
	l.purgeLocked(nowNano)

	// ---- 成功位：已完成数 + 在途数一起看 ----
	var successEntry *requestLimitWindow
	if maxSuccess > 0 {
		successEntry = l.success[key]
		if successEntry != nil {
			successEntry.window = window
			successEntry.lastTouch = nowNano
			successEntry.prune(nowNano - int64(window))
		}
	}
	if maxSuccess > 0 {
		completed, inFlight := 0, 0
		if successEntry != nil {
			completed, inFlight = len(successEntry.marks), successEntry.inFlight
		}
		if completed >= maxSuccess {
			// 已完成数到上限：Retry-After 等到窗口里第一笔足够腾位的记账滑出。
			retryAfter := time.Second
			if successEntry != nil {
				retryAfter = successEntry.retryAfter(nowNano, window, maxSuccess)
			}
			return requestLimitDecision{
				current:    completed,
				limit:      maxSuccess,
				retryAfter: retryAfter,
				kind:       requestLimitKindSuccess,
			}, nil
		}
		if completed+inFlight >= maxSuccess {
			// 腾位的是「某个在途请求结算」，不是某一笔滑窗记账到期：窗口算式给不出意义，
			// 固定 1 秒短值让调用方稍后再试（计划：仅在途占满时用短 Retry-After）。
			return requestLimitDecision{
				current:    completed + inFlight,
				limit:      maxSuccess,
				retryAfter: time.Second,
				kind:       requestLimitKindSuccessInFlight,
			}, nil
		}
	}

	// ---- 总请求数 ----
	if maxRequests > 0 {
		requestEntry := l.requests[key]
		if requestEntry != nil {
			requestEntry.window = window
			requestEntry.lastTouch = nowNano
			requestEntry.prune(nowNano - int64(window))
			if len(requestEntry.marks) >= maxRequests {
				return requestLimitDecision{
					current:    len(requestEntry.marks),
					limit:      maxRequests,
					retryAfter: requestEntry.retryAfter(nowNano, window, maxRequests),
					kind:       requestLimitKindRequests,
				}, nil
			}
		}
	}

	// ---- 两项都过：写总量标记 + 占成功在途位 ----
	decision := requestLimitDecision{allowed: true, limit: maxRequests, kind: requestLimitKindRequests}
	var slot *requestLimitSuccessSlot
	if maxSuccess > 0 {
		entry, ok := l.successBucketLocked(key, window, nowNano)
		if !ok {
			// 成功表满且没有「过期且无在途」的桶可回收：只拒这次需要新建桶的准入。
			// 不写总量标记（准入没成，更不该占请求数名额）。
			return requestLimitDecision{
				limit:      maxSuccess,
				retryAfter: time.Second,
				kind:       requestLimitKindSuccessCapacity,
			}, nil
		}
		entry.inFlight++
		slot = &requestLimitSuccessSlot{limiter: l, key: key}
	}
	if maxRequests > 0 {
		entry := l.bucketLocked(requestLimitTableRequests, key, window, nowNano)
		entry.prune(nowNano - int64(window))
		entry.marks = append(entry.marks, nowNano)
		decision.current = len(entry.marks)
	}
	return decision, slot
}

// settleSuccess 结算一次成功位（幂等，只有第一次生效）。
//
// 成功：在途位 -1、按**完成时刻**（锁内取）补一笔进滑窗；失败：只归还在途位。
// 总量标记不退 —— 请求已经来过一次，失败也占过发作额度。
func (l *requestLimitLimiter) settleSuccess(slot *requestLimitSuccessSlot, success bool) {
	if l == nil || slot == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if slot.settled {
		return
	}
	slot.settled = true
	entry := l.success[slot.key]
	if entry == nil {
		// 桶已经不在了（进程内表被 ResetRequestLimits 清空，或它从未建成）：不凭空造桶，
		// 也不记一笔负的在途。
		return
	}
	nowNano := requestLimitNow().UnixNano()
	entry.lastTouch = nowNano
	if entry.inFlight > 0 {
		entry.inFlight--
	}
	if !success {
		return
	}
	window := entry.window
	if window <= 0 {
		window = time.Minute
	}
	// 完成时刻补记：长请求跨窗口时，它记的是“什么时候真的成功”，不是“什么时候进门”。
	entry.prune(nowNano - int64(window))
	entry.marks = append(entry.marks, nowNano)
}

// reset 清空全部窗口（测试防串味用；生产不调用）。
func (l *requestLimitLimiter) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = make(map[requestLimitCounterKey]*requestLimitWindow)
	l.success = make(map[requestLimitCounterKey]*requestLimitWindow)
	l.lastPurge = 0
}

// requestLimiter 是进程内唯一的一份窗口。
var requestLimiter = newRequestLimitLimiter()

// ResetRequestLimits 清空窗口。生产代码不调用；测试用它避免用例互相串味
// （同 balancer.ResetChannelGates 的用法）。
func ResetRequestLimits() {
	requestLimiter.reset()
	requestLimitSettingCache.mu.Lock()
	requestLimitSettingCache.valid = false
	requestLimitSettingCache.mu.Unlock()
}

// RequestLimitAdmissionContextKey 存这次请求的准入结果（报告 R7「保存请求级准入结果，
// handler 只读」）。
const RequestLimitAdmissionContextKey = "request_limit_admission"

// RequestLimitAdmission 是「用户 × 方案 请求次数限制」对这次请求的判定结果。
//
// 只由 APIKeyAuth 出口写一次；handler 需要时用 RequestLimitAdmissionOf 只读。
type RequestLimitAdmission struct {
	UserID int
	// PlanID 是计数桶（有效方案 ID），0 = 无方案桶。
	PlanID        int
	Layer         string
	WindowMinutes int
	MaxRequests   int
	MaxSuccess    int
}

// RequestLimitAdmissionOf 只读地取这次请求的准入结果。
// ok=false 表示这道闸没判过它：整层没启用、端点不限、没用户身份，或者请求在闸门之前就被拒了。
func RequestLimitAdmissionOf(c *gin.Context) (RequestLimitAdmission, bool) {
	if c == nil {
		return RequestLimitAdmission{}, false
	}
	value, ok := c.Get(RequestLimitAdmissionContextKey)
	if !ok {
		return RequestLimitAdmission{}, false
	}
	admission, ok := value.(RequestLimitAdmission)
	return admission, ok
}

// admitRequestLimit 是「用户 × 方案 请求次数限制」的统一闸门，由 APIKeyAuth 在
// **鉴权成功后、c.Next() 之前的成功出口**调一次（不按路径接线，所有出口自动覆盖）。
//
// 返回值：
//   - rejected=true：已经写好 429（含 Retry-After 头与 body，并落了请求日志），
//     调用方立刻 Abort + return，不要再往下走任何闸门；
//   - finish 非 nil：这次请求已占下一个成功在途位，调用方在 handler 跑完之后调它一次
//     （一次性结算：成功记一笔、失败/取消/panic 只归还在途位）。
//
// 直接放行、不计数（也不写 429）的两种情况见 resolveRequestLimit：整层没启用/读不到默认，
// 或这条路由选档但方案解析失败 —— 后者让端点自己的 403/400 说话（报告 H3）。
func admitRequestLimit(c *gin.Context, apiKey model.APIKey, owner model.User) (finish func(), rejected bool) {
	if c == nil || c.Request == nil {
		return nil, false
	}
	// 每请求只在 APIKeyAuth 出口扣一次（R7）：上下文里已经有准入结果，就说明这条请求
	// 已经被判过、已经记过账。任何后续/重复的调用（比如路由上多挂一层 APIKeyAuth）
	// 都只读不扣，杜绝同一条请求被两个入口各扣一次；也不会漏扣（所有出口都经过这里）。
	if _, admitted := RequestLimitAdmissionOf(c); admitted {
		return nil, false
	}
	// **一次选档（不管计数开关开不开）**：计数开关不是授权开关 —— 选档端点的授权快照
	// 就是这一次解析的结果，写进上下文给 relay 与 handler 共用（报告 H3 合并条件 2）。
	// 闸门只负责把它算进哪个桶，不再自己解析第二遍。
	plan, planErr := requestLimitResolvePlanForRoute(c, apiKey.ID, owner.ID)
	layer, planID, countable := resolveRequestLimit(c, owner, plan, planErr)
	if !countable || layer.unlimited() {
		return nil, false
	}
	if owner.ID <= 0 {
		// 没有用户身份的请求（理论上过不了鉴权）不该被一条共享窗口误伤，直接放行。
		return nil, false
	}
	// 计数桶只有 (用户, 有效方案 ID) 两项：同用户多 Key 同方案合计、换方案分桶，
	// 见文件头 R10/R18。
	key := requestLimitCounterKey{userID: owner.ID, planID: planID}
	// 准入与预留是一次原子动作：两项上限都看过之后才写总量标记、才占成功在途位。
	decision, slot := requestLimiter.admit(key, layer.maxRequests, layer.maxSuccess, layer.window())
	if !decision.allowed {
		writeRequestLimitRejection(c, layer, decision, planID, apiKey, owner)
		return nil, true
	}
	c.Set(RequestLimitAdmissionContextKey, RequestLimitAdmission{
		UserID:        owner.ID,
		PlanID:        planID,
		Layer:         layer.label,
		WindowMinutes: layer.windowMinutes,
		MaxRequests:   layer.maxRequests,
		MaxSuccess:    layer.maxSuccess,
	})
	if slot == nil {
		// 零成功上限（maxSuccess<=0）：没有成功预留，也就不需要在 handler 返回时结算。
		return nil, false
	}
	// 进门先注册失败归还：终态状态同时挂在 gin 上下文（下面这个 finish）与请求上下文
	// （relay 的终态记账只有 ctx）上，两边拿到的都是同一个一次性结算对象。
	state := &requestLimitTerminalState{slot: slot}
	c.Set(requestLimitTerminalContextKey, state)
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestLimitTerminalCtxKey{}, state))
	return func() { state.settleAuto(c) }, false
}

// ---- 成功位的终态结算（M1） ----

// requestLimitTerminalContextKey 是 gin 上下文里存终态状态的键（handler 返回时的兜底结算用）。
const requestLimitTerminalContextKey = "request_limit_terminal"

// requestLimitTerminalCtxKey 是**请求上下文**里的同一个状态：relay 的终态记账只有 ctx，
// 没有 gin.Context，靠这个键把同一个一次性结算对象传出去。
type requestLimitTerminalCtxKey struct{}

// requestLimitTerminalState 是一条请求的成功位结算状态。
//
// 两个入口抢着结算，但只有第一次生效：
//   - relay 在**明确终态**（流正常收尾、实时会话正常终态、任务被受理……）主动调
//     RequestLimitSettleTerminal；
//   - APIKeyAuth 的 finish 在 handler 返回时兜底：没收到明确终态就按最终 HTTP 状态 < 400 判。
type requestLimitTerminalState struct {
	slot *requestLimitSuccessSlot
	mu   sync.Mutex
	// settled 只在本锁内读写；真正的记账由 slot 在 limiter.mu 内做。
	settled bool
}

// settle 结算一次（幂等）。返回 true 表示这一次真的结算了。
func (t *requestLimitTerminalState) settle(success bool) bool {
	if t == nil || t.slot == nil {
		return false
	}
	t.mu.Lock()
	if t.settled {
		t.mu.Unlock()
		return false
	}
	t.settled = true
	t.mu.Unlock()
	// 不持 state.mu 去拿 limiter.mu：两把锁不同时持有，不可能互相等。
	t.slot.settle(success)
	return true
}

// settleAuto 是 handler 返回时的兜底：已经结算过就什么都不做（**明确终态优先**）；否则按
// requestLimitAutoSucceeded 的口径判，只有真成功终态才记成功。
//
// 普通请求（非流式）的终态就是状态码，这条兜底足够；流式/实时会话的 200/101 头已经在
// relay 那边由 RequestLimitSettleTerminal 提前结算，轮不到这里。
// 这里绝不把「handler 正常返回」当成成功：走到这条兜底时多半没有明确终态，状态码是唯一
// 依据 —— 而状态码自己也会撒谎（客户端取消时见 requestLimitAutoSucceeded）。
func (t *requestLimitTerminalState) settleAuto(c *gin.Context) {
	if t == nil || t.slot == nil {
		return
	}
	t.mu.Lock()
	settled := t.settled
	t.mu.Unlock()
	if settled {
		return
	}
	t.settle(requestLimitAutoSucceeded(c))
}

// requestLimitAutoSucceeded 是兜底口径「这次算不算真成功终态」，两道关按顺序判：
//
//  1. 请求取消优先于状态码。客户端中途断开时 net/http 会取消请求上下文，而这条路径上的
//     handler 往往一个字节都没写就返回 —— gin 的 ResponseWriter 初值就是 200，`Status()`
//     读到的是那个默认 200，不是任何终态；已经写过 200 再断开（流式响应）也一样，头写出去
//     只证明开始、不证明跑完。拿它当成功等于白送一个成功位，所以取消 = 只归还在途位。
//  2. 否则才看最终 HTTP 状态 < 400。
func requestLimitAutoSucceeded(c *gin.Context) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	if requestCanceled(c) {
		return false
	}
	return c.Writer.Status() < requestLimitSucceededMaxStatus
}

// requestCanceled 报告这条请求的客户端连接是否已经没了：请求上下文被取消（客户端断开）或
// 超时。它是「取消」这件事在 gin 侧唯一可信的证据。
func requestCanceled(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	ctx := c.Request.Context()
	return ctx != nil && ctx.Err() != nil
}

// requestLimitTerminalStateOf 取出本次请求的终态状态（gin 上下文）。
func requestLimitTerminalStateOf(c *gin.Context) *requestLimitTerminalState {
	if c == nil {
		return nil
	}
	value, ok := c.Get(requestLimitTerminalContextKey)
	if !ok {
		return nil
	}
	state, _ := value.(*requestLimitTerminalState)
	return state
}

// requestLimitTerminalStateFromContext 取出本次请求的终态状态（请求上下文）。
func requestLimitTerminalStateFromContext(ctx context.Context) *requestLimitTerminalState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(requestLimitTerminalCtxKey{}).(*requestLimitTerminalState)
	return state
}

// RequestLimitSettleTerminal 由 relay 在**明确的业务终态**记账点调一次（success=true 表示
// 这次请求确实成功），送达方式是准入时写进请求上下文的那个一次性结算对象。
//
// 为什么不能只看 HTTP 状态：流式响应的 200 头在真实内容/错误到达之前就写出去了，WebSocket
// 的 101 也只证明握手升级。拿「头已写 200/101」当成功，会让一次仅心跳后失败、流中拒绝、
// 客户端中途断开全部计成成功。relay 里唯一同时知道业务终态的地方是各族转发的终态记账
// （internal/relay 的 metricsSave），所以结算接在那里：重复调用幂等，第一次结算为准。
//
// 没有任何准入（闸关、maxSuccess=0、内部测试请求）时是空操作。
func RequestLimitSettleTerminal(ctx context.Context, success bool) {
	state := requestLimitTerminalStateFromContext(ctx)
	if state == nil {
		return
	}
	state.settle(success)
}

// RequestLimitSettleTerminalOf 与 RequestLimitSettleTerminal 同义，只给手上是 gin 上下文的
// 调用点用（实时语音会话退出、异步任务受理）。
func RequestLimitSettleTerminalOf(c *gin.Context, success bool) {
	state := requestLimitTerminalStateOf(c)
	if state == nil {
		return
	}
	state.settle(success)
}

// requestLimitRouteSemantics 是一条路由的「方案语义」分类（报告 H3）。
//
// 为什么要分类而不是“一律读方案头”：限速层的桶必须是这条端点**实际用的**方案。
// 端点自己用方案选路时，解析结果必须两边共用（见 requestLimitResolvePlanForRoute）；
// 端点根本不选档时（任务查询、模型清单、批量图片、控制台自助），读方案头只会
// 拿一个与处理无关的桶去卡它（而且错的方案头会先吃一个 429，把端点原本的
// 权限错误/归属查询盖掉）。
type requestLimitRouteSemantics int

const (
	// requestLimitRouteNoPlan：这条路由不选档 —— 固定落「无方案」桶（planID = 0），
	// 不读方案头、也不调 op.AccessPlanSelect。
	requestLimitRouteNoPlan requestLimitRouteSemantics = iota
	// requestLimitRoutePlan：这条路由自己会按方案选路（relay.selectRouteGroup 及其
	// 各家族入口）—— 解析一次方案，授权、计数、实际处理共用这个结果。
	requestLimitRoutePlan
)

// requestLimitRouteSemanticsFor 把入站路径映射到上面的两类（完整路由清单见文件头）。
//
// 默认是「选档」：转发类端点绝大多数自己就按方案选路，漏登记的代价是“少卡一个桶”，
// 比“把真实推理错记进无方案桶”可控。已知的无选档路由全部在下面逐条列出。
func requestLimitRouteSemanticsFor(method, requestPath string) requestLimitRouteSemantics {
	cleaned := path.Clean("/" + strings.TrimSpace(requestPath))

	// 控制台 Key 自助接口（login/stats/list/…）：自查，没有方案语义（报告 R9）。
	if cleaned == "/api" || strings.HasPrefix(cleaned, "/api/") {
		return requestLimitRouteNoPlan
	}
	// 模型清单/详情：按 Key 可见方案聚合，强套方案会改变查询可见性（报告 R9）。
	if requestLimitModelMetadataPath(method, cleaned) {
		return requestLimitRouteNoPlan
	}
	// 任务查询：按任务归属读已落库的行（或向任务所属渠道问状态），不选档。
	if requestLimitTaskQueryPath(method, cleaned) {
		return requestLimitRouteNoPlan
	}
	// 批量图片整族（含提交）：batchimage 按全局渠道选渠，方案级上限不覆盖它，
	// 明确定义为无方案口径（理由见文件头）。
	if requestLimitBatchImagePath(cleaned) {
		return requestLimitRouteNoPlan
	}
	// /v1/messages/count_tokens 是本地 tiktoken 估算，一次上游都不打。
	if method == http.MethodPost && cleaned == "/v1/messages/count_tokens" {
		return requestLimitRouteNoPlan
	}
	return requestLimitRoutePlan
}

// requestLimitTaskQueryPath 判断是不是“查已有任务”的路由：
//   - GET /v1/tasks、GET /v1/tasks/{id}（统一任务查询，跨族，由 handler 按 key 的族过滤）；
//   - GET /v1/videos*（含 /generations、/edits、/extensions 的 :id 与 /content）；
//   - GET /v1/video/generations/{id}（new-api 视频查询别名）；
//   - GET /v1/images/tasks/{id}（异步生图任务查询）；
//   - GET /mj/task/{id}/fetch|image-seed、POST /mj/task/list-by-condition（按任务所属渠道问）。
//
// 提交不在这条分支：POST /v1/tasks/{kind}、POST /v1/video/generations、POST /v1/videos* 都是
// 委托给原生提交，仍然按方案选路。
func requestLimitTaskQueryPath(method, cleanedPath string) bool {
	if method == http.MethodPost {
		return cleanedPath == "/mj/task/list-by-condition"
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if cleanedPath == "/v1/tasks" {
		return true
	}
	if rest, ok := strings.CutPrefix(cleanedPath, "/v1/tasks/"); ok {
		// POST /v1/tasks/{kind} 是提交：只有单段 id 的 GET 才是查询。
		return rest != "" && !strings.Contains(rest, "/")
	}
	if cleanedPath == "/v1/videos" || strings.HasPrefix(cleanedPath, "/v1/videos/") {
		return true
	}
	if strings.HasPrefix(cleanedPath, "/v1/video/") {
		return true
	}
	if cleanedPath == "/v1/images/tasks" || strings.HasPrefix(cleanedPath, "/v1/images/tasks/") {
		return true
	}
	return strings.HasPrefix(cleanedPath, "/mj/task/")
}

// requestLimitBatchImagePath 判断是不是批量图片那一族（提交与查询都算）。
func requestLimitBatchImagePath(cleanedPath string) bool {
	return cleanedPath == "/v1/images/batches" || strings.HasPrefix(cleanedPath, "/v1/images/batches/")
}

// requestLimitModelMetadataPath 判断是不是「只读模型清单/详情」：只有它们是无方案语义的转发路径。
// /v1beta/models/{model}:generateContent 是 POST 的真实推理，仍然按方案桶算。
func requestLimitModelMetadataPath(method, cleanedPath string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if cleanedPath == "/v1/models" || strings.HasPrefix(cleanedPath, "/v1/models/") {
		return true
	}
	return cleanedPath == "/v1beta/models" || strings.HasPrefix(cleanedPath, "/v1beta/models/")
}

// writeRequestLimitRejection 写 429：响应头 Retry-After（秒）+ body 里同一个秒数，
// 并落一条运营可见的请求日志（error_code=request_limited）。
//
// 头只在没写过任何字节时写得出；本函数只在进入转发之前被调用，所以实际永远写得出来。
func writeRequestLimitRejection(c *gin.Context, layer requestLimitLayer, decision requestLimitDecision, planID int, apiKey model.APIKey, owner model.User) {
	seconds := int((decision.retryAfter + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	if !c.Writer.Written() {
		c.Header("Retry-After", strconv.Itoa(seconds))
	}
	message := requestLimitMessage(layer, decision, planID, seconds)
	requestLimitLogRejection(c, apiKey, owner, message)
	writeRequestLimitErrorBody(c, message)
}

// requestLimitBucketLabel 把计数桶写成给人看的一段：运营看日志时能分清是哪条窗口挡的
// （报告 R24：拒绝事件要能在独立限流观测里认出来，不能误读成渠道故障）。
func requestLimitBucketLabel(planID int) string {
	if planID > 0 {
		return "plan #" + strconv.Itoa(planID)
	}
	return "no plan"
}

// requestLimitMessage 是给客户端与日志共用的一句话：写清是「哪一层、哪个桶、多少/上限、多久后能再来」。
func requestLimitMessage(layer requestLimitLayer, decision requestLimitDecision, planID int, seconds int) string {
	what := "requests"
	switch decision.kind {
	case requestLimitKindSuccess:
		what = "successful requests"
	case requestLimitKindSuccessInFlight:
		// 在途占满：已完成数还没到上限，当前数目是「已完成 + 在途」。
		what = "successful requests in flight"
	case requestLimitKindSuccessCapacity:
		what = "successful request windows"
	}
	return "request limit exceeded: " + what + " " + strconv.Itoa(decision.current) + "/" + strconv.Itoa(decision.limit) +
		" in " + strconv.Itoa(layer.windowMinutes) + "m (" + layer.label + ", bucket " + requestLimitBucketLabel(planID) +
		"), retry after " + strconv.Itoa(seconds) + "s"
}

// writeRequestLimitErrorBody 按入站协议写 429 body：/responses（含 backend-api/codex）
// 走 OpenAI 的 {"error":{message,type,code}} 形状（cursor 的 responses 解析器只认这个），
// 其余维持 octopus 既有的 {code,error_code,message}（与 relay.writeRelayErrorPreStream 同口径）。
func writeRequestLimitErrorBody(c *gin.Context, message string) {
	if c != nil && c.Request != nil && c.Request.URL != nil && requestLimitResponsesPath(c.Request.URL.Path) {
		resp.OpenAIError(c, http.StatusTooManyRequests, "rate_limit_error", requestLimitCode, message)
		return
	}
	resp.ErrorWithCode(c, http.StatusTooManyRequests, requestLimitCode, message)
}

// requestLimitResponsesPath 与 relay.isResponsesInboundPath 同口径（不改 relay 那边，
// 中间件不能 import relay：relay 的测试 import 了本包，反向依赖会成环）。
func requestLimitResponsesPath(requestPath string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(requestPath), "/")
	if cleaned == "" {
		return false
	}
	return strings.HasSuffix(cleaned, "/responses") || strings.Contains(cleaned, "/responses/")
}

// requestLimitLogRejection 落一条「上游从未被触达」的请求日志（与 relay 的
// savePreRoutingFailureRelayLog 同一套词汇），运营在日志页能按 error_code 找到它。
//
// 行里刻意没有用量、没有渠道、没有上游身份：这次请求一次上游都没打，也不计入统计
// （error_strategy 带 stats_counted=false，op.relayLogExcludedFromModelTelemetry 认这个前缀）。
// 落库失败只记 warn：拒绝本身不能因为日志写不进去而变成 500。
func requestLimitLogRejection(c *gin.Context, apiKey model.APIKey, owner model.User, message string) {
	requestPath := ""
	if c.Request != nil && c.Request.URL != nil {
		requestPath = c.Request.URL.Path
	}
	// request_ip 已经由 APIKeyAuth 在前面写进上下文（闸门在它的成功出口）；
	// 万一哪条接线没写，再自己解一次同一口径的客户端 IP，别让日志行丢来源。
	requestIP := c.GetString("request_ip")
	if requestIP == "" {
		requestIP = ResolveClientIP(c)
	}
	relayLog := model.RelayLog{
		UserID:             owner.ID,
		APIKeyID:           apiKey.ID,
		RequestIP:          requestIP,
		Time:               time.Now().Unix(),
		RequestEndpoint:    requestLimitEndpointName(requestPath),
		RequestPath:        requestPath,
		Error:              message,
		ErrorCode:          model.RelayLogErrorCodeRequestLimited,
		ErrorStatus:        http.StatusTooManyRequests,
		ErrorStrategy:      model.RelayLogErrorStrategyLocalRequestLimit,
		UsageSource:        model.RelayLogUsageSourceNoUsage,
		UsageMissingReason: model.RelayLogUsageMissingReasonNoInternalResponse,
	}
	if c.Request != nil {
		relayLog.RequestUserAgent = requestLimitTruncateUserAgent(c.Request.UserAgent())
	}
	// 名字直接从手上这两个对象取（APIKeyAuth 已经把它们读进来了）：少两次缓存/库查询。
	relayLog.RequestAPIKeyName = apiKey.Name
	relayLog.UserName = owner.Username
	if err := op.RelayLogAdd(c.Request.Context(), relayLog); err != nil {
		log.Warnf("failed to save request limited relay log: %v", err)
	}
}

// requestLimitEndpointName 把路径映射成日志里的请求接口名：与 relay.endpointNameForInbound /
// cleanRelayEndpointName 同口径（认得的前几条给短名，其余去前缀后把 / 与 : 换成 _）。
func requestLimitEndpointName(requestPath string) string {
	cleaned := strings.TrimSpace(requestPath)
	switch {
	case cleaned == "/v1/chat/completions" || cleaned == "/chat/completions":
		return "chat"
	case cleaned == "/v1/responses" || cleaned == "/responses" || cleaned == "/backend-api/codex/responses":
		return "responses"
	case cleaned == "/v1/messages":
		return "messages"
	case cleaned == "/v1/embeddings":
		return "embeddings"
	case strings.HasPrefix(cleaned, "/v1beta/"):
		return "gemini_generate_content"
	}
	name := strings.TrimPrefix(cleaned, "/")
	name = strings.TrimPrefix(name, "v1/")
	name = strings.TrimPrefix(name, "v1beta/")
	name = strings.Trim(name, "/")
	name = strings.ReplaceAll(name, ":", "_")
	name = strings.ReplaceAll(name, "/", "_")
	if name == "" {
		return "unknown"
	}
	return name
}

// requestLimitTruncateUserAgent 按 rune 截断到 512（与 relay.truncateUserAgentForLog 同口径）。
func requestLimitTruncateUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	if r := []rune(ua); len(r) > 512 {
		return string(r[:512])
	}
	return ua
}
