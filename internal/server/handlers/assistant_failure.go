package handlers

import (
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/admin/assistant"
)

const failureInstruction = `用户问本站按时间或用户统计失败、谁失败最多、相关原因或举例时，跨页直接用 inspect_failures，不需选号、切页、手动筛选；不从历史、当前选项、消费榜或样本猜排行。昨天用 yesterday，今天用 today，近24小时用 last_24h。只有明确追查某用户才填 user_id。只问已选单条请求时仍用 inspect_request。
按本轮站内统计口径（排除不计入统计的请求）说明时区、范围、用户 ID、最终失败数/请求数、主要已记录分类和可用样本（log_id 保持完整字符串，附时间）。重试后成功已计入成功，不算失败；未归属不参与用户排行，注意并列和筛选范围。分类只列留存明细前三，状态或个例不能证明根因。coverage=partial 要说明局限，none 不等于零；没有样本、分类或覆盖就明说。失败查询不授权读取正文或更改任何对象。`

// Only added after Auth, AdminOnly and the interactive login check, and only
// when on_demand is explicitly enabled. This does not supply a draft target.
func (a *assistantRun) addFailureTools() {
	a.tools = append(a.tools, assistant.AgentTool{
		Name:        "inspect_failures",
		Description: "跨页只读：聚合统计范围内所有用户的最终失败和总请求，按失败数列前五、已记录分类及代表样本。必选 period 或同时填 from、to，不可混用；不传 user_id 即查全站，无需选择对象。",
		Parameters: json.RawMessage(`{"type":"object","properties":{
			"period":{"type":"string","enum":["yesterday","today","last_24h"]},
			"from":{"type":"string","description":"统计时区起日 YYYY-MM-DD，含当天"},
			"to":{"type":"string","description":"统计时区止日 YYYY-MM-DD，含当天，不能晚于今天，最多90天"},
			"user_id":{"type":"integer","minimum":1,"description":"可选，仅追查明确指定的用户 ID"}
		},"additionalProperties":false}`),
	})
	a.add("inspect_failure_sample", "需要补查渠道编号、逐次状态、耗时与关联审查阶段时使用；log_id 必须是本轮 inspect_failures 已返回的样本字符串，不读正文。", "log_id")
}
