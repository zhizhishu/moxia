package model

import "testing"

func TestNormalizeAPIKeyEndpointFamiliesAcceptsOpenAIAlias(t *testing.T) {
	families, err := NormalizeAPIKeyEndpointFamilies([]APIKeyEndpointFamily{"openai", APIKeyEndpointFamilyGemini})
	if err != nil {
		t.Fatalf("normalize endpoint families: %v", err)
	}
	want := []APIKeyEndpointFamily{
		APIKeyEndpointFamilyOpenAICompatible,
		APIKeyEndpointFamilyGemini,
	}
	if len(families) != len(want) {
		t.Fatalf("families length: got %#v want %#v", families, want)
	}
	for i := range want {
		if families[i] != want[i] {
			t.Fatalf("families: got %#v want %#v", families, want)
		}
	}
}

// 未知值必须整份拒绝：NormalizeAPIKeyEndpointFamilies 不能只返回「认识的那一部分」，
// 否则调用方拿到一个被悄悄裁剪的列表，等于把范围放大（EffectiveEndpointFamilies 因此 fail-closed）。
func TestNormalizeAPIKeyEndpointFamiliesRejectsUnknownValue(t *testing.T) {
	for name, families := range map[string][]APIKeyEndpointFamily{
		"plain unknown":    {"telegram"},
		"unclassified":     {APIKeyEndpointFamilyUnclassified},
		"empty value":      {""},
		"unknown in a set": {APIKeyEndpointFamilyOpenAICompatible, "telegram", APIKeyEndpointFamilyVideo},
	} {
		normalized, err := NormalizeAPIKeyEndpointFamilies(families)
		if err == nil {
			t.Fatalf("%s: want an error for %#v, got %#v", name, families, normalized)
		}
		if normalized != nil {
			t.Fatalf("%s: a rejected list must not come back partially normalized: %#v", name, normalized)
		}
	}
}

// 合法别名（大小写 / 首尾空白 / 下划线写法）照旧认，并且归一成规范顺序 + 去重：
// 上一条里的「未知」是真正的未知，不是把带空白的合法写法一起误杀。
func TestNormalizeAPIKeyEndpointFamiliesCanonicalizesAliases(t *testing.T) {
	normalized, err := NormalizeAPIKeyEndpointFamilies([]APIKeyEndpointFamily{
		" videos ", "Claude", "openai_compatible", APIKeyEndpointFamilyGemini, "gemini",
	})
	if err != nil {
		t.Fatalf("normalize aliases: %v", err)
	}
	want := AllAPIKeyEndpointFamilies()
	if len(normalized) != len(want) {
		t.Fatalf("aliases length: got %#v want %#v", normalized, want)
	}
	for i := range want {
		if normalized[i] != want[i] {
			t.Fatalf("aliases: got %#v want %#v", normalized, want)
		}
	}
}

// 三态：nil 与显式空切片都是「不限」（四项全放行），非空是白名单；
// 列表里只要有一个未知值就整份作废 —— EffectiveEndpointFamilies 返回 nil，
// 于是连它自己点过名的族也一律拒绝（宁严不宽）。
func TestAPIKeyEffectiveEndpointFamiliesTriState(t *testing.T) {
	for name, stored := range map[string][]APIKeyEndpointFamily{
		"nil":   nil,
		"empty": {},
	} {
		key := APIKey{EndpointFamilies: stored}
		if got := len(key.EffectiveEndpointFamilies()); got != len(AllAPIKeyEndpointFamilies()) {
			t.Fatalf("%s: unrestricted key must allow every family, got %d of %d", name, got, len(AllAPIKeyEndpointFamilies()))
		}
		for _, family := range AllAPIKeyEndpointFamilies() {
			if !key.AllowsEndpointFamily(family) {
				t.Fatalf("%s: unrestricted key must allow %s", name, family)
			}
		}
	}

	three := APIKey{EndpointFamilies: []APIKeyEndpointFamily{
		APIKeyEndpointFamilyOpenAICompatible,
		APIKeyEndpointFamilyAnthropic,
		APIKeyEndpointFamilyGemini,
	}}
	if got := len(three.EffectiveEndpointFamilies()); got != 3 {
		t.Fatalf("three-family key: got %d families want 3", got)
	}
	if three.AllowsEndpointFamily(APIKeyEndpointFamilyVideo) {
		t.Fatal("three-family key must not allow video")
	}
	for _, family := range []APIKeyEndpointFamily{
		APIKeyEndpointFamilyOpenAICompatible,
		APIKeyEndpointFamilyAnthropic,
		APIKeyEndpointFamilyGemini,
	} {
		if !three.AllowsEndpointFamily(family) {
			t.Fatalf("three-family key must allow %s", family)
		}
	}

	poisoned := APIKey{EndpointFamilies: []APIKeyEndpointFamily{
		APIKeyEndpointFamilyOpenAICompatible,
		APIKeyEndpointFamilyAnthropic,
		"telegram",
		APIKeyEndpointFamilyVideo,
	}}
	if got := poisoned.EffectiveEndpointFamilies(); got != nil {
		t.Fatalf("poisoned key must resolve to nil (fail-closed), got %#v", got)
	}
	for _, family := range AllAPIKeyEndpointFamilies() {
		if poisoned.AllowsEndpointFamily(family) {
			t.Fatalf("poisoned key must deny %s even though it was listed", family)
		}
	}

	// 查询族本身不认识（中间件对未归类路径返回的就是它）：对「不限」的 Key 也是拒。
	if (APIKey{}).AllowsEndpointFamily(APIKeyEndpointFamilyUnclassified) {
		t.Fatal("unclassified query family must never be allowed")
	}
}
