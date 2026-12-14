package relay

import (
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// request_audit_sample.go — 审查记录 SampleText 的取原文口径（落库侧）。
//
// 记录要能回查「拦住/命中的是什么」，存的是请求正文原文、不打码；但只留前
// requestaudit.MaxSampleBytes（24KiB，与审查取样、指纹同一预算）。截断只处理被预算
// 切开的那一个 UTF-8 符号：正文内部原有的无效字节照原样保留（不做 ToValidUTF8 之类的
// 修复），否则存下来的原文与当时送审的样本对不上。

// truncateAuditSampleUTF8 取正文前 maxBytes 字节的原文；预算非正返回空串。未超预算时
// 原样返回（非法 UTF-8 也不清洗）；超过预算时按预算切，并去掉被那次切开的末尾符号
// （最多 3 字节：4 字节 rune 只切到前 3 个字节的情形）。
func truncateAuditSampleUTF8(raw []byte, maxBytes int) string {
	if maxBytes <= 0 || len(raw) == 0 {
		return ""
	}
	if len(raw) <= maxBytes {
		return string(raw)
	}
	return string(trimSplitRuneTail(raw[:maxBytes]))
}

// trimSplitRuneTail 去掉尾部被预算切开的 UTF-8 符号：从末尾往前最多看 3 个字节找首字节，
// 该序列还不完整（FullRune=false）就截掉这段前缀。以 ASCII 结束、序列完整、或本来就是
// 明确无效的序列（FullRune=true，如 E0 80）都原样返回——只修「切」，不修「坏」。
func trimSplitRuneTail(b []byte) []byte {
	for back := 1; back < utf8.UTFMax && back <= len(b); back++ {
		if !utf8.RuneStart(b[len(b)-back]) {
			continue // 续字节：首字节可能在更前面
		}
		if utf8.FullRune(b[len(b)-back:]) {
			return b
		}
		return b[:len(b)-back]
	}
	return b
}

// auditSampleText 取 recordAuditRecord 落 SampleText 的原文：任何输入都遵守
// requestaudit.MaxSampleBytes 预算。恰好预切的 SampleOnly（正文 >32MiB 的取样）特殊在
// 于 Body 本身就是在 MaxSampleBytes 处切出来的片段，存储侧不再截断，只把那次切开的
// 末尾符号去掉；不重塑 Body、不修内部原有无效字节。
func auditSampleText(input requestaudit.RequestInput) string {
	if input.SampleOnly && len(input.Body) == requestaudit.MaxSampleBytes {
		return string(trimSplitRuneTail(input.Body))
	}
	return truncateAuditSampleUTF8(input.Body, requestaudit.MaxSampleBytes)
}

// 只在命中时保存实际进入该阶段的文字；图像和系统提示不冒充审核文本。
func auditStageSample(input requestaudit.RequestInput, method requestaudit.MethodOutcome) string {
	switch method.Method {
	case requestaudit.MethodDecisions:
		if input.SampleOnly {
			return auditSampleText(input)
		}
		return method.Sample
	case requestaudit.MethodOpenAI:
		return method.Sample
	default:
		return auditSampleText(input)
	}
}
