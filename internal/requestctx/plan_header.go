package requestctx

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// PlanHeaderNames 是「点名方案（access plan）」的**选路**请求头，按优先级排列。
//
//	X-Moxia-Plan > X-Moxia-Group
//
// 取第一个 trim 空白后非空的值，后面的一个都不看。选路（relay）、限速计桶
// （middleware）、模型清单与档内范围（handlers）必须**都**走 PlanHeader：同一条请求
// 在两处解析出不同的档，就会按 A 档计桶、按 B 档放行。
//
// Route B「纯血 Moxia」：只有这两个 Moxia 新名能选路。改名前的 X-Octopus-Plan /
// X-Octopus-Group 一个都不在这个名单里（它们仍在 LegacyPlanHeaderNames 里，**只用于
// 剥离和脱敏**）——旧名即使被客户端发上来，也解析不出任何档，请求按「没点名」处理。
//
// 这里的名字是小写：出站剥头表（relay.hopByHopHeaders）按小写查表。
var PlanHeaderNames = []string{
	"x-moxia-plan",
	"x-moxia-group",
}

// LegacyPlanHeaderNames 是改名前的旧方案头。**只用于剥离与脱敏，绝不选路**：
//
//   - 剥离：出站请求一个字节都不许把它们带给上游（旧名进了上游就等于把本地选档泄漏
//     出去，且可能被上游当成未知头）；
//   - 脱敏：遥测不记它们的值，也不进客户端指纹哈希（见 internal/telemetry.capture）。
//
// 任何「读这几个头来选档」的新代码都是 bug：把旧名重新接回选路，等于把 Route B 的
// 单一口径拆回两套。
var LegacyPlanHeaderNames = []string{
	"x-octopus-plan",
	"x-octopus-group",
}

// StrippedPlanHeaderNames 是「一个都不许出站、一个都不许进遥测」的方案头全名单：
// 新名（PlanHeaderNames）+ 旧名（LegacyPlanHeaderNames）。
//
// 它是**唯一**的剥离/脱敏口径，两个消费方必须用这一份，不许自己各列四条：
//
//   - Team 2 的 relay 出站剥头表（relay.hopByHopHeaders）；
//   - internal/telemetry 的遥测遮蔽名单（那边因为「telemetry 只许 import 标准库」的
//     边界，镜像了一份同值列表，并由 telemetry 的测试与本变量逐字比对锁定）。
//
// 顺序固定：先新名、后旧名。
var StrippedPlanHeaderNames = []string{
	"x-moxia-plan",
	"x-moxia-group",
	"x-octopus-plan",
	"x-octopus-group",
}

// PlanHeader 返回这次请求点名的方案（没有就是空串）。它是方案头的唯一解析入口。
func PlanHeader(c *gin.Context) string {
	if c == nil {
		return ""
	}
	return PlanHeaderFrom(c.GetHeader)
}

// PlanHeaderFrom 是 PlanHeader 的纯核心：给一个头取值函数就够，测试不用造请求，
// 也不依赖 gin。只认 PlanHeaderNames（Moxia 新名）里的头；旧名解析不出来。
func PlanHeaderFrom(lookup func(string) string) string {
	if lookup == nil {
		return ""
	}
	for _, name := range PlanHeaderNames {
		if value := strings.TrimSpace(lookup(name)); value != "" {
			return value
		}
	}
	return ""
}
