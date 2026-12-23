package model

import "strings"

// 品牌值与历史数据导入的纯函数层：没有 DB、IO、环境变量或日志。
// 旧值归一仅用于迁移 035 与备份导入，不挂在在线设置保存/读取路径。

const (
	// BrandDisplayName 是产品对外展示名：写给人类看的位置（邮件 FromName 等）。
	// 机器可见的标识（env 前缀、错误码、hash 命名空间）各有自己的常量，不用这一个。
	BrandDisplayName = "Moxia"
	// LegacyBrandDisplayName 是改名前的展示名。只出现在「精确等于才归一」的判定里，
	// 永远不作为新写入的值。
	LegacyBrandDisplayName = "Octopus"
)

const (
	// UpstreamErrorBodyModeMoxiaStandard 是「上游错误体 = 标准」的现行取值。
	UpstreamErrorBodyModeMoxiaStandard = "moxia_standard"
	// UpstreamErrorBodyModeUnified 是统一对外报错档位（2026-12 新默认）：凡上游类失败
	// （429/5xx、上游鉴权/资源问题、超时、断连、全部候选失败、救援窗口耗尽）一律投影成
	// 503 + service_unavailable，Anthropic 侧 overloaded_error；只有请求格式/参数、上下文
	// 超长、内容政策与本网关自己的鉴权/限额/配额拒绝照实返回。旧档位语义一个字都不改。
	UpstreamErrorBodyModeUnified = "unified"
	// LegacyUpstreamErrorBodyModeOctopusStandard 仅供迁移与备份导入识别旧值。
	LegacyUpstreamErrorBodyModeOctopusStandard = "octopus_standard"
)

// NormalizeUpstreamErrorBodyMode 把上游错误体的取值收敛成现行写法：
// octopus_standard -> moxia_standard。其它值（空串、redacted_upstream、custom_message、
// 以及任何未知值）原样返回——判定未知值该不该拒绝是 Validate 的事，这里不替它做主。
func NormalizeUpstreamErrorBodyMode(value string) string {
	if strings.TrimSpace(value) == LegacyUpstreamErrorBodyModeOctopusStandard {
		return UpstreamErrorBodyModeMoxiaStandard
	}
	return value
}

// IsMoxiaStandardErrorBodyMode reports whether value selects the current standard mode.
func IsMoxiaStandardErrorBodyMode(value string) bool {
	return strings.TrimSpace(value) == UpstreamErrorBodyModeMoxiaStandard
}

// IsAcceptedUpstreamErrorBodyMode 是 upstream_error_body_mode 在线保存的唯一白名单：
// 空串按默认档处理，其余只认现行四个取值。旧值（octopus_standard）仍由迁移/导入归一，
// 不在写入路径接受——那是 Validate 的职责，这里只回答"能不能存"。
func IsAcceptedUpstreamErrorBodyMode(value string) bool {
	switch strings.TrimSpace(value) {
	case "", "redacted_upstream", "custom_message", UpstreamErrorBodyModeUnified:
		return true
	}
	return IsMoxiaStandardErrorBodyMode(value)
}

// LegacySettingSecretMaskValue 是改名前的「保持原值」保存哨兵。
//
// 旧前端的本地产物、浏览器里缓冲的旧响应、旧备份都可能把它回传回来。
// 只认新哨兵，等于让一次设置保存把真秘密覆盖成这个字面量——所以判定走
// IsSecretMaskValue（两边都认），而不是直接比较某个常量。
const LegacySettingSecretMaskValue = "__OCTOPUS_SECRET_KEPT__"

// IsSecretMaskValue reports whether value is the「保持原值」sentinel in either the
// current (__MOXIA_SECRET_KEPT__) or the legacy (__OCTOPUS_SECRET_KEPT__) spelling.
func IsSecretMaskValue(value string) bool {
	switch value {
	case SettingSecretMaskValue, LegacySettingSecretMaskValue:
		return true
	}
	return false
}

// 生成型提示词块的成对分隔符（与前端 prompt-identity.ts 逐字节一致）。
//
// 这是「品牌模板一键套用」写入的那一段的边界：只有边界本身归我们，段内正文是管理员
// 自己的内容（里面出现 Octopus 之类的字也照样保留）。改名只改边界，不改正文，也不
// 猜任何别的分隔符写法。
const (
	// MoxiaPromptBlockBegin / MoxiaPromptBlockEnd 是现行（Moxia）分隔符。
	MoxiaPromptBlockBegin = "【Moxia 助手身份预设开始】"
	MoxiaPromptBlockEnd   = "【Moxia 助手身份预设结束】"
	// LegacyMoxiaPromptBlockBegin / LegacyMoxiaPromptBlockEnd 是改名前的分隔符。
	// 旧版前端写入的提示词里仍然是它们，迁移只把这两个字符串换成上面两个。
	LegacyMoxiaPromptBlockBegin = "【Octopus 助手身份预设开始】"
	LegacyMoxiaPromptBlockEnd   = "【Octopus 助手身份预设结束】"
)

// RewriteBrandPromptMarker 只把**唯一一对、顺序正确**的旧生成块分隔符换成现行分隔符，
// 段内正文逐字节保留。
//
// 什么情况不动（保守）：
//   - 没有旧分隔符（含已经是新分隔符的、或根本没有生成块的自定义提示词）；
//   - 只有开始或只有结束（半块）、两个以上旧块（重复/嵌套）、结束在开始之前；
//   - 文本里已经出现新分隔符（新旧混用 = 形状不明）。
//
// 幂等：换过一次之后旧分隔符不再存在，再跑结果不变。
func RewriteBrandPromptMarker(text string) string {
	if text == "" {
		return text
	}
	if strings.Count(text, LegacyMoxiaPromptBlockBegin) != 1 || strings.Count(text, LegacyMoxiaPromptBlockEnd) != 1 {
		// 没有旧分隔符（0/0）也走这一支：直接原样返回。
		return text
	}
	begin := strings.Index(text, LegacyMoxiaPromptBlockBegin)
	end := strings.Index(text, LegacyMoxiaPromptBlockEnd)
	if begin < 0 || end < begin {
		return text // 结束在开始之前：形状不明，不动
	}
	if strings.Contains(text, MoxiaPromptBlockBegin) || strings.Contains(text, MoxiaPromptBlockEnd) {
		return text // 新旧混用：不猜，不动
	}
	bodyStart := begin + len(LegacyMoxiaPromptBlockBegin)
	return text[:begin] + MoxiaPromptBlockBegin + text[bodyStart:end] + MoxiaPromptBlockEnd + text[end+len(LegacyMoxiaPromptBlockEnd):]
}

// NormalizeBrandSettingValueOnImport 只在迁移 035 与备份导入边界归一历史默认值。
// 在线保存不调用它：管理员内容（包括 FromName）必须原样保留。
func NormalizeBrandSettingValueOnImport(key SettingKey, value string) string {
	switch key {
	case SettingKeyUpstreamErrorBodyMode:
		return NormalizeUpstreamErrorBodyMode(value)
	case SettingKeyPromptOverrideSystem:
		return RewriteBrandPromptMarker(value)
	case SettingKeyEmailSMTPFromName:
		if value == LegacyBrandDisplayName {
			return BrandDisplayName
		}
	}
	return value
}
