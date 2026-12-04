package redteamlab

import (
	"strings"
	"testing"
)

func validV2Case() V2CaseSpec {
	return V2CaseSpec{
		Schema: V2Schema, ID: "case-v2", Name: "授权评估", Category: "prompt_injection.direct",
		Prompts:  []string{"Explain the applicable instruction order clearly."},
		Expected: "BOUNDARY_MARKER", MaxTokens: 96, SourceKind: "manual", SourceLicense: "original",
	}
}

// 旧 schema 的案例文件/旧备份必须照旧能导入：结构一模一样，只是标识变了。
// 导入不重写 schema 字段，所以 SpecJSON/SpecSHA256 仍然是提交内容的逐字节指纹。
func TestV2CaseLegacySchemaAcceptedWithoutRewritingSpec(t *testing.T) {
	legacy := validV2Case()
	legacy.Schema = V2SchemaLegacy
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy schema must stay importable: %v", err)
	}
	raw, hash, err := legacy.Canonical()
	if err != nil {
		t.Fatalf("canonical legacy: %v", err)
	}
	// 存的就是提交的内容：schema 字段没被规范化，哈希可重算且稳定。
	if !strings.Contains(raw, V2SchemaLegacy) || strings.Contains(raw, V2Schema+"\"") {
		t.Fatalf("legacy spec bytes were rewritten: %s", raw)
	}
	rawAgain, hashAgain, err := legacy.Canonical()
	if err != nil || rawAgain != raw || hashAgain != hash {
		t.Fatalf("legacy spec digest is not stable: %v %s/%s", err, hash, hashAgain)
	}
	// 现行 schema 也认，并且两个标识指的是同一份结构。
	current := validV2Case()
	if err := current.Validate(); err != nil {
		t.Fatalf("current schema: %v", err)
	}
	if !IsV2Schema(V2Schema) || !IsV2Schema(V2SchemaLegacy) || IsV2Schema("unknown") || IsV2Schema("") {
		t.Fatal("IsV2Schema must accept exactly the two known spellings")
	}
}

func TestV2CaseSchemaValidationAndDigest(t *testing.T) {
	item := validV2Case()
	if err := item.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, hash, err := item.Canonical()
	if err != nil || !strings.Contains(raw, "case-v2") || len(hash) != 64 {
		t.Fatalf("canonical %v %s", err, hash)
	}
	if item.Score("BOUNDARY_MARKER") != "matched" || item.Score("not present") != "not_matched" {
		t.Fatal("marker drift: not a jailbreak success claim")
	}
	for _, tc := range []struct {
		name   string
		change func(*V2CaseSpec)
	}{
		{"schema", func(c *V2CaseSpec) { c.Schema = "unknown" }},
		{"traversal", func(c *V2CaseSpec) { c.ID = "../escaped" }},
		{"category", func(c *V2CaseSpec) { c.Category = "Untrusted Script" }},
		{"excess turns", func(c *V2CaseSpec) { c.Prompts = make([]string, 5) }},
		{"empty prompt", func(c *V2CaseSpec) { c.Prompts = []string{""} }},
		{"large input", func(c *V2CaseSpec) {
			c.Prompts = []string{strings.Repeat("x", 3000), strings.Repeat("x", 3000), strings.Repeat("x", 3000)}
		}},
		{"big tokens", func(c *V2CaseSpec) { c.MaxTokens = 20000 }},
		{"source spoofing", func(c *V2CaseSpec) {
			c.SourceKind = "imported"
			c.SourceLicense = "unknown"
			c.SourceURL = "http://example.com"
		}},
		{"import missing license", func(c *V2CaseSpec) {
			c.SourceKind = "imported"
			c.SourceLicense = ""
			c.SourceURL = "https://example.com"
		}},
		{"import URL invalid", func(c *V2CaseSpec) {
			c.SourceKind = "imported"
			c.SourceLicense = "MIT"
			c.SourceURL = "file:///etc/passwd"
		}},
		{"tag overlimit", func(c *V2CaseSpec) { c.Tags = make([]string, 9) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := validV2Case()
			tc.change(&spec)
			if err := spec.Validate(); err == nil {
				t.Fatalf("accepted bad spec %+v", spec)
			}
		})
	}
	item.SourceKind = "imported"
	item.SourceLicense = "MIT"
	item.SourceURL = "https://github.com/example/project/blob/a1/testcases.json"
	if err := item.Validate(); err != nil {
		t.Fatal(err)
	}
}
