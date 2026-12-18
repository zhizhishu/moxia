package model

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/modelverify/numberdist"
)

// HlwyCheckpoint holds the active segment's durable accounting, never credentials.
type HlwyCheckpoint struct {
	StartedMS         int64 `json:"started_ms"`
	ElapsedMS         int64 `json:"elapsed_ms"`
	Failures          int   `json:"failures"`
	FailedAtClaim     int   `json:"failed_at_claim"`
	UnresolvedAtClaim int   `json:"unresolved_at_claim"`
}

// hlwyModelStem 取型号名的末段并去掉 MMDD 日期后缀。
//
// 请求侧可能是 "vendor/deepseek-v4.1-flash-1017"（渠道前缀 + 采集日期），基准侧是
// 内置文件名 "deepseek-v4.1-flash"；两者指的是同一个型号，比较前先归一到这里。
func hlwyModelStem(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(hlwyDateSuffix.ReplaceAllString(strings.TrimSpace(s), ""))
}

// HlwyBuiltinStem 从内置基准 id（hlwy-builtin:<文件名 stem>@<hash12>）取出文件名 stem。
//
// 这里查的是**快照元数据是否自洽**，不是防篡改：来源类别必须是内置件；id 必须是
// numberdist.deriveID 生成的内置形状（前缀 + 非空 stem + payload_sha256 前 12 位）；
// 来源路径必须正好是 data/hlwy/<stem>.json。五项全对上才认它是「我们发布的官方件」，
// 从而挡掉导入件、自采件、手改过的报告，以及把 A 型号的文件当成 B 型号的依据。
// 它证明不了数字没被替换过——报告本来由服务器生成，这层拦的是形状错误与张冠李戴。
func HlwyBuiltinStem(b numberdist.Baseline) (string, bool) {
	if b.Source.Kind != numberdist.SourceBuiltin {
		return "", false
	}
	rest, ok := strings.CutPrefix(b.ID, "hlwy-builtin:")
	if !ok {
		return "", false
	}
	stem, suffix, tagged := strings.Cut(rest, "@")
	if !tagged || strings.TrimSpace(stem) == "" {
		return "", false
	}
	if len(suffix) != 12 || !strings.HasPrefix(b.PayloadSHA256, suffix) {
		return "", false
	}
	if b.Source.Path != hlwyBuiltinPathPrefix+stem+".json" {
		return "", false
	}
	return stem, true
}

// hlwySameModel 判断基准文件名是否与请求型号/上游型号同名（忽略大小写与日期后缀）。
func hlwySameModel(stem, requested, upstream string) bool {
	n := hlwyModelStem(stem)
	if n == "" {
		return false
	}
	return strings.EqualFold(n, requested) || strings.EqualFold(n, upstream)
}

// hlwyVerdict 按 hlwy 原规则复算顶层判定：返回整数百分比、verdict、一句人话说明。
//
// 只有三个条件同时成立才给结论：本轮可评分（样本够且可对照）、主对照是 hlwy 内置
// 基准（形状校验见 hlwyBuiltinStem）、且该基准文件名与请求型号/上游型号同名
// （去掉 MMDD 日期后缀后比较）。少任何一条都只能说「像哪份基准」，不能替用户回答
// 「是不是正品」——拿 A 型号的官方分布去判 B 型号，结论连方向都可能是错的。
func hlwyBuiltinStem(b numberdist.Baseline) (string, bool) { return HlwyBuiltinStem(b) }

func canonicalHlwyName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func (r HlwyAuditReport) hlwyVerdict() (int, string, string) {
	bc := r.BaselineComparison
	if !bc.Scorable {
		return 0, HlwyVerdictUnknown, ""
	}
	requested, upstream := hlwyModelStem(r.RequestedModel), hlwyModelStem(r.UpstreamModel)
	seriesChosen := false
	note := "无基线，不评估（没有该型号的 hlwy 官方基准）。"
	for _, b := range bc.BaselineSnapshots {
		stem, ok := hlwyBuiltinStem(b)
		if !ok {
			continue
		}
		// Version zero is the original stored verdict; validate history with its original rule.
		exact := hlwySameModel(stem, requested, upstream)
		if r.MatchVersion >= 2 {
			req, up := canonicalHlwyName(r.RequestedModel), canonicalHlwyName(r.UpstreamModel)
			target := up
			if target == "" {
				target = req
			}
			// A recorded alias may differ, but two different known official identities conflict.
			conflict := false
			if req != target {
				for _, candidate := range bc.BaselineSnapshots {
					cs, known := HlwyBuiltinStem(candidate)
					if known && canonicalHlwyName(cs) == req {
						conflict = true
						break
					}
				}
			}
			exact = canonicalHlwyName(stem) == target && !conflict
			if !exact && b.ID == bc.ChosenBaselineID && (hlwyModelStem(stem) == hlwyModelStem(target) || conflict) {
				seriesChosen = true
			}
		}
		if !exact {
			continue
		}
		if b.ID != bc.ChosenBaselineID {
			note = "无基线，不评估（未选用该型号的 hlwy 官方基准）。"
			continue
		}
		// 主对照不必是排名第一（别的型号更像不代表它是官方件），所以按 BaselineID 取行。
		for _, m := range bc.Matches {
			if m.BaselineID != b.ID || !isFiniteFloat(m.Overall) ||
				m.Overall < 0 || m.Overall > 1 {
				continue
			}
			pct, verdict := hlwyPercentOf(m.Overall)
			return pct, verdict, fmt.Sprintf(
				"按 hlwy 规则：%s（一致率 %d%%，不是「真品概率」）。", hlwyVerdictLabel(verdict), pct)
		}
		return 0, HlwyVerdictUnknown, "所选 hlwy 官方基准缺少可用的一致率，不判定真伪。"
	}
	if seriesChosen {
		note = "仅作系列或映射差异对照，不给精确版本判定。"
	}
	return 0, HlwyVerdictUnknown, note
}
