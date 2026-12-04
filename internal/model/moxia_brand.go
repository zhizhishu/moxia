package model

import "strings"

// Moxia 化的纯函数层（方案 B 车道 B）。
//
// 这里只放**纯**字符串判定与替换：没有 DB、没有 IO、不看环境变量、不打日志。
// 迁移 035、备份导入、启动修复、设置页保存与 relay 读侧全都调这一份，
// 于是「旧值还能读、新值写出去、导入不越权」只有一处定义。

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
	// LegacyUpstreamErrorBodyModeOctopusStandard 是改名前的同一档取值。历史配置、
	// 历史备份与旧版前端仍然会送来它，所以读、写、导入三路都必须认。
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

// IsMoxiaStandardErrorBodyMode reports whether value selects the「标准」错误体。
// 读侧用它而不是直接比较常量：旧写法在历史行与备份里会长期存在，
// 比较口径必须两边都认，否则一次改名等于把老配置的语义换掉。
func IsMoxiaStandardErrorBodyMode(value string) bool {
	switch strings.TrimSpace(value) {
	case UpstreamErrorBodyModeMoxiaStandard, LegacyUpstreamErrorBodyModeOctopusStandard:
		return true
	}
	return false
}

// SettingKeyLegacyOctopusKeyCompat 控制改名前的 sk-octopus-* API key 是否继续被接受。
//
// 【默认 true】改名不该让线上正在用的 key 一夜失效：默认仍然认旧前缀，运维确认所有
// 调用方都换成 sk-moxia-* 之后可以关，关掉即只认新前缀。认证侧（A 车道）读这个开关；
// 这里只负责出厂值、布尔校验与迁移/导入归位。
//
// 定义在这个新文件而不是 setting.go：那个文件有冻结的行数上限，不因为改名再加一行。
const SettingKeyLegacyOctopusKeyCompat SettingKey = "legacy_octopus_key_compat"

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

// NormalizeBrandSettingValueOnWrite 是设置**保存**路径的归一（只有相对值语义安全的那一项）。
//
// 只归一 upstream_error_body_mode：新旧写法指的是同一个配置项，写进去就是现行写法。
// 不碰 email_smtp_from_name 这类“值本身就是管理员内容”的设置——保存必须原样落库，
// 否则管理员每次保存都可能被我们改成别的字。
func NormalizeBrandSettingValueOnWrite(key SettingKey, value string) string {
	if key == SettingKeyUpstreamErrorBodyMode {
		return NormalizeUpstreamErrorBodyMode(value)
	}
	return value
}

// NormalizeBrandSettingValueOnStartup 是启动修复路径的归一：写入安全子集 + 生成块分隔符。
// 它不碰 email_smtp_from_name（同上：那不是我们的值）。
func NormalizeBrandSettingValueOnStartup(key SettingKey, value string) string {
	value = NormalizeBrandSettingValueOnWrite(key, value)
	if key == SettingKeyPromptOverrideSystem {
		return RewriteBrandPromptMarker(value)
	}
	return value
}

// NormalizeBrandSettingValueOnImport 是**一次性边界**（迁移 035 与备份导入）的归一：
// 在启动子集之上，额外把「精确等于改名前出厂默认值」的 email_smtp_from_name 收敛成新名。
//
// 只在迁移/导入这种一次性节点用，绝不挂在每次保存上：管理员真的把 FromName 再填回
// "Octopus" 是他人为的选择，保存路径必须尊重它。
func NormalizeBrandSettingValueOnImport(key SettingKey, value string) string {
	value = NormalizeBrandSettingValueOnStartup(key, value)
	if key == SettingKeyEmailSMTPFromName && value == LegacyBrandDisplayName {
		return BrandDisplayName
	}
	return value
}
