package model

import (
	"strings"
	"testing"
)

// 改名后的保存哨兵只多不少：新的 __MOXIA_SECRET_KEPT__ 是现行写法，旧的
// __OCTOPUS_SECRET_KEPT__ 仍然必须被当成「保持原值」。旧前端、浏览器里缓存的旧响应、
// 旧备份都会把旧哨兵回传回来；只认新哨兵等于让一次保存把真秘密覆盖成字面量。
func TestSecretMaskValueAcceptsBothSpellings(t *testing.T) {
	if SettingSecretMaskValue != "__MOXIA_SECRET_KEPT__" {
		t.Fatalf("SettingSecretMaskValue = %q, want __MOXIA_SECRET_KEPT__", SettingSecretMaskValue)
	}
	for _, value := range []string{SettingSecretMaskValue, "__OCTOPUS_SECRET_KEPT__", LegacySettingSecretMaskValue} {
		if !IsSecretMaskValue(value) {
			t.Fatalf("IsSecretMaskValue(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "***", "__MOXIA_SECRET_KEPT__ ", "secret", "moXia_secret_kept"} {
		if IsSecretMaskValue(value) {
			t.Fatalf("IsSecretMaskValue(%q) = true, want false", value)
		}
	}
}

func TestLegacyKeyCompatNotSeeded(t *testing.T) {
	for _, s := range DefaultSettings() {
		if s.Key == SettingKey("legacy_octopus_key_compat") {
			t.Fatal("removed key compatibility setting must not be seeded")
		}
	}
}

// 仅迁移/导入归一旧错误体档位，在线写入校验不再接受旧写法。
func TestUpstreamErrorBodyModeNormalization(t *testing.T) {
	if UpstreamErrorBodyModeMoxiaStandard != "moxia_standard" {
		t.Fatalf("current mode literal changed: %q", UpstreamErrorBodyModeMoxiaStandard)
	}
	cases := map[string]string{
		"octopus_standard":  "moxia_standard",
		"moxia_standard":    "moxia_standard",
		"":                  "",
		"redacted_upstream": "redacted_upstream",
		"custom_message":    "custom_message",
		"something_else":    "something_else",
	}
	for in, want := range cases {
		if got := NormalizeUpstreamErrorBodyMode(in); got != want {
			t.Fatalf("NormalizeUpstreamErrorBodyMode(%q) = %q, want %q", in, got, want)
		}
	}
	if IsMoxiaStandardErrorBodyMode("octopus_standard") || !IsMoxiaStandardErrorBodyMode("moxia_standard") {
		t.Fatal("IsMoxiaStandardErrorBodyMode must only accept the current spelling")
	}
	if IsMoxiaStandardErrorBodyMode("redacted_upstream") || IsMoxiaStandardErrorBodyMode("") {
		t.Fatal("IsMoxiaStandardErrorBodyMode must not accept other modes")
	}
	for _, value := range []string{"moxia_standard", "", "redacted_upstream", "custom_message", "unified"} {
		if err := (&Setting{Key: SettingKeyUpstreamErrorBodyMode, Value: value}).Validate(); err != nil {
			t.Fatalf("Validate(%q) = %v, want nil", value, err)
		}
	}
	for _, value := range []string{"octopus_standard", "upstream"} {
		if err := (&Setting{Key: SettingKeyUpstreamErrorBodyMode, Value: value}).Validate(); err == nil {
			t.Fatalf("Validate(%q) must reject legacy or unknown body modes", value)
		}
	}
	if got := NormalizeBrandSettingValueOnImport(SettingKeyUpstreamErrorBodyMode, "octopus_standard"); got != UpstreamErrorBodyModeMoxiaStandard {
		t.Fatalf("import body mode = %q, want %q", got, UpstreamErrorBodyModeMoxiaStandard)
	}
	if got := NormalizeBrandSettingValueOnImport(SettingKeyUpstreamErrorBodyMode, "redacted_upstream"); got != "redacted_upstream" {
		t.Fatalf("import touched another value: %q", got)
	}
}

// SMTP FromName 是「值本身就是管理员内容」：保存路径一个字都不许改（否则每次保存都
// 可能把管理员填的名字换成我们的），只有一次性边界（迁移/导入）才把精确等于改名前的
// 出厂默认值收敛成新名字。
func TestSMTPFromNameNormalizedOnlyOnOneShotBoundaries(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Octopus", BrandDisplayName},
		{BrandDisplayName, BrandDisplayName},
		{"Octopus Support", "Octopus Support"},
		{"Octopus 服务通知", "Octopus 服务通知"},
		{"", ""},
	}
	for _, tc := range cases {
		// 一次性边界（迁移 035 / 备份导入）才收敛精确旧默认值。
		if got := NormalizeBrandSettingValueOnImport(SettingKeyEmailSMTPFromName, tc.in); got != tc.want {
			t.Fatalf("import normalization(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// 其它设置项在任何路径都不许被改名成品牌词。
	for _, key := range []SettingKey{SettingKeyUpstreamErrorCustom, SettingKeyStatsTimezone, SettingKeyAdminToken} {
		if got := NormalizeBrandSettingValueOnImport(key, "Octopus"); got != "Octopus" {
			t.Fatalf("import(%s) rewrote an unrelated setting: %q", key, got)
		}
	}
	// 出厂默认值本身已经是新名字。
	seeded := map[SettingKey]string{}
	for _, s := range DefaultSettings() {
		seeded[s.Key] = s.Value
	}
	if got := seeded[SettingKeyEmailSMTPFromName]; got != BrandDisplayName {
		t.Fatalf("email_smtp_from_name default = %q, want %q", got, BrandDisplayName)
	}
}

// 生成块的迁移只换**边界字符串**，段内正文逐字节不动（正文里出现 Octopus 的定制句子
// 也照样保留）。半块、重复块、顺序颠倒、新旧混用一律保守不动。
func TestRewriteBrandPromptMarkerOnlySwapsKnownDelimiters(t *testing.T) {
	oldBegin, oldEnd := LegacyMoxiaPromptBlockBegin, LegacyMoxiaPromptBlockEnd
	newBegin, newEnd := MoxiaPromptBlockBegin, MoxiaPromptBlockEnd

	customBody := "你是 Octopus 助手，对外名称沿用 Octopus 品牌。\n回答风格：简洁。"
	legacyBlock := "自定义前缀\n" + oldBegin + "\n" + customBody + "\n" + oldEnd + "\n自定义后缀"
	want := "自定义前缀\n" + newBegin + "\n" + customBody + "\n" + newEnd + "\n自定义后缀"
	if got := RewriteBrandPromptMarker(legacyBlock); got != want {
		t.Fatalf("RewriteBrandPromptMarker = %q, want %q", got, want)
	}
	// 段内正文（含 Octopus 字样）必须逐字节保留。
	if !strings.Contains(want, customBody) {
		t.Fatalf("body was mutated: %q", want)
	}
	if got := RewriteBrandPromptMarker(want); got != want {
		t.Fatalf("RewriteBrandPromptMarker is not idempotent: %q", got)
	}

	unchanged := []string{
		"",
		"完全自定义的提示词，提到 Octopus 也不算生成块。",
		"只有开始 " + oldBegin + " 没有结束",
		"只有结束 " + oldEnd,
		oldEnd + " 顺序颠倒 " + oldBegin,
		oldBegin + " 第一块 " + oldEnd + " " + oldBegin + " 第二块 " + oldEnd,
		newBegin + " 已经是新块 " + newEnd,
		newBegin + " 混用 " + oldEnd,
		oldBegin + " 混用 " + newEnd,
	}
	for _, text := range unchanged {
		if got := RewriteBrandPromptMarker(text); got != text {
			t.Fatalf("RewriteBrandPromptMarker(%q) = %q, want unchanged", text, got)
		}
	}
}
