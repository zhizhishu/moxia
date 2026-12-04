package requestctx

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// PlanHeaderNames 是「点名方案（access plan）」的请求头，按优先级排列。
//
//	X-Moxia-Plan > X-Moxia-Group > X-Octopus-Plan > X-Octopus-Group
//
// 取第一个 trim 空白后非空的值，后面的一个都不看——与改造前「Plan 优先、Group 兜底」
// 是同一套空白语义，只是多了 Moxia 新名与 Octopus 旧名的先后。选路（relay）、限速
// 计桶（middleware）、模型清单与档内范围（handlers）必须**都**走 PlanHeader：
// 同一条请求在两处解析出不同的档，就会按 A 档计桶、按 B 档放行。
//
// 这里的名字是小写：出站剥头表（relay.hopByHopHeaders）按小写查表，四个头共用这一份
// 名单；internal/relay 有测试钉住两边一致，四个头一个都不许漏剥。
var PlanHeaderNames = []string{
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
// 也不依赖 gin。优先级与空白语义见 PlanHeaderNames。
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
