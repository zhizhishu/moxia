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

// 改名兼容开关出厂必须是「开」：改名当天不能让线上正在用的 sk-octopus-* key 一夜失效。
// 同时它必须只接受 true/false —— 写成 1/yes 会被认证侧的布尔解析静默当成关，
// 等于悄悄把所有人的旧 key 停掉。
func TestLegacyOctopusKeyCompatDefaultAndValidation(t *testing.T) {
	seeded := map[SettingKey]string{}
	for _, s := range DefaultSettings() {
		seeded[s.Key] = s.Value
	}
	got, ok := seeded[SettingKeyLegacyOctopusKeyCompat]
	if !ok {
		t.Fatalf("DefaultSettings must seed %s", SettingKeyLegacyOctopusKeyCompat)
	}
	if got != "true" {
		t.Fatalf("%s default = %q, want true", SettingKeyLegacyOctopusKeyCompat, got)
	}
	if string(SettingKeyLegacyOctopusKeyCompat) != "legacy_octopus_key_compat" {
		t.Fatalf("setting key literal changed: %q", SettingKeyLegacyOctopusKeyCompat)
	}
	for value, wantOK := range map[string]bool{"true": true, "false": true, "1": false, "yes": false, "": false, "TRUE": false} {
		err := (&Setting{Key: SettingKeyLegacyOctopusKeyCompat, Value: value}).Validate()
		if wantOK && err != nil {
			t.Fatalf("Validate(%q) = %v, want nil", value, err)
		}
		if !wantOK && err == nil {
			t.Fatalf("Validate(%q) = nil, want error", value)
		}
	}
}

// 上游错误体的两种写法：新写法是现行值，旧写法在历史配置/备份/旧前端里长期存在，
// 读、写、导入三路都必须认。未知值仍然要被拒绝（不能靠归一悄悄放行）。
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
	if !IsMoxiaStandardErrorBodyMode("octopus_standard") || !IsMoxiaStandardErrorBodyMode("moxia_standard") {
		t.Fatal("IsMoxiaStandardErrorBodyMode must accept both spellings")
	}
	if IsMoxiaStandardErrorBodyMode("redacted_upstream") || IsMoxiaStandardErrorBodyMode("") {
		t.Fatal("IsMoxiaStandardErrorBodyMode must not accept other modes")
	}
	for _, value := range []string{"octopus_standard", "moxia_standard", "", "redacted_upstream", "custom_message"} {
		if err := (&Setting{Key: SettingKeyUpstreamErrorBodyMode, Value: value}).Validate(); err != nil {
			t.Fatalf("Validate(%q) = %v, want nil", value, err)
		}
	}
	if err := (&Setting{Key: SettingKeyUpstreamErrorBodyMode, Value: "upstream"}).Validate(); err == nil {
		t.Fatal("unknown body mode must still be rejected")
	}
	// 保存/启动/导入三条路径对这一个键都是同一个口径（幂等）。
	for _, normalize := range []func(SettingKey, string) string{
		NormalizeBrandSettingValueOnWrite,
		NormalizeBrandSettingValueOnStartup,
		NormalizeBrandSettingValueOnImport,
	} {
		if got := normalize(SettingKeyUpstreamErrorBodyMode, "octopus_standard"); got != UpstreamErrorBodyModeMoxiaStandard {
			t.Fatalf("body mode normalization = %q, want %q", got, UpstreamErrorBodyModeMoxiaStandard)
		}
		if got := normalize(SettingKeyUpstreamErrorBodyMode, "redacted_upstream"); got != "redacted_upstream" {
			t.Fatalf("body mode normalization touched another value: %q", got)
		}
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
		// 保存与启动修复都不碰它。
		if got := NormalizeBrandSettingValueOnWrite(SettingKeyEmailSMTPFromName, tc.in); got != tc.in {
			t.Fatalf("save normalization changed FromName: %q -> %q", tc.in, got)
		}
		if got := NormalizeBrandSettingValueOnStartup(SettingKeyEmailSMTPFromName, tc.in); got != tc.in {
			t.Fatalf("startup normalization changed FromName: %q -> %q", tc.in, got)
		}
	}
	// 其它设置项在任何路径都不许被改名成品牌词。
	for _, key := range []SettingKey{SettingKeyUpstreamErrorCustom, SettingKeyStatsTimezone, SettingKeyAdminToken} {
		for _, normalize := range []func(SettingKey, string) string{
			NormalizeBrandSettingValueOnWrite,
			NormalizeBrandSettingValueOnStartup,
			NormalizeBrandSettingValueOnImport,
		} {
			if got := normalize(key, "Octopus"); got != "Octopus" {
				t.Fatalf("normalize(%s) rewrote an unrelated setting: %q", key, got)
			}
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
