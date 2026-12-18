package numberdist

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"sync"
)

// builtinFS 内嵌 hlwy 基准原始字节（LGPL-2.1，见 data/hlwy/README.md 与 LICENSE）。
//
//go:embed data/hlwy/*.json
var builtinFS embed.FS

const BuiltinCount = 11

const builtinDir = "data/hlwy"

// builtinSHA256 是内嵌文件的固定摘要清单；加载时逐个校验，防止数据被静默改动。
var builtinSHA256 = map[string]string{
	"index.json":                    "95747ac78e7cfb4825ca10b7150be7e559defdfde9613fd88904041d50d46b4f",
	"claude-fable-5-1.json":         "62446cc136c7fdcfd25634b277d79a09f311d7fe43f40d80227de2a98f12c125",
	"claude-fable-5-2.json":         "bd78575099743d86eda047f7a014e3723e7bcb85d774a50477436bd8663f524d",
	"claude-opus-5-5.json":          "c7aca3804ea73e47490fc5df751f813711ea907b98e2b7117eae2afb918e2388",
	"claude-opus-5.json":            "ced94eeb10bd9e1a6b510e3be127b7bfc379e7dc556f8e656071b7bdd19ea6ec",
	"claude-sonnet-5-5.json":        "7ac4733fcdf198c5b4ad00a91ca8d07830f84a811f0ae5838da35315290134e1",
	"deepseek-v4.1-flash-1017.json": "8408bc560b9abe6daafe90dc42d3ff95b6e7d833cce3ef10c2cefd7ed70ec75d",
	"deepseek-v4.1-flash-1214.json": "0c12692dd402855a9fe394fadcaac0d6c42952ea477b87586d917970ac929f30",
	"deepseek-v4.1-flash.json":      "0fa7cac44edcc2a17188a2d0a5179b4d08b2ac966c2d63d9a28fc135f90de9be",
	"gpt-6-astra.json":              "4d3ad135d4fcca8799f3b783353c55ff8a8df8d42c1137c8c55a01174c7ecb8c",
	"gpt-6.2-astra.json":            "ddfa06451fe305b243ab09e636b1340ae502a24a9cec6fa74aa54ad4d9311398",
	"gpt-6.2-sol.json":              "5ee4da1e7852d155b2cfcc9b05b6a402273f11077b9667de65d1fde3764362fb",
}

// builtinSource 是内置数据的固定来源声明（固定 commit，不随构建变化）。
var builtinSource = Source{
	Kind:   SourceBuiltin,
	Repo:   "hlwy",
	Commit: "ae80671e08458f7772bed35e73849e1572962be8",
	Path:   builtinDir,
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var (
	builtinOnce sync.Once
	builtinData []Baseline
	builtinErr  error
)

// LoadBuiltins 加载 11 份内嵌基准，返回相互独立的深拷贝（调用方可安全改动）。
//
// 校验：index.json 列出的每份文件 sha256 必须与清单一致；解析后必须恰好 11 份、
// ID 互不相同、分布合法。任一失败返回错误，绝不返回半份数据。
func LoadBuiltins() ([]Baseline, error) {
	builtinOnce.Do(func() {
		builtinData, builtinErr = loadBuiltins()
	})
	if builtinErr != nil {
		return nil, builtinErr
	}
	return cloneAll(builtinData), nil
}

func loadBuiltins() ([]Baseline, error) {
	indexRaw, ok := builtinFile("index.json")
	if !ok {
		return nil, fmt.Errorf("缺少或损坏内置基准清单 index.json")
	}
	var names []string
	if err := decodeJSON(indexRaw, &names); err != nil {
		return nil, fmt.Errorf("解析内置清单失败: %w", err)
	}
	if len(names) != BuiltinCount {
		return nil, fmt.Errorf("内置基准应为 11 份，实测 %d", len(names))
	}

	out := make([]Baseline, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		raw, ok := builtinFile(name + ".json")
		if !ok {
			return nil, fmt.Errorf("缺少或损坏内置基准 %s.json", name)
		}
		src := builtinSource
		src.Path = builtinDir + "/" + name + ".json"
		b, err := buildBaseline(raw, src, DefaultMaxNumbers, true)
		if err != nil {
			return nil, fmt.Errorf("内置基准 %s 解析失败: %w", name, err)
		}
		if seen[b.ID] {
			return nil, fmt.Errorf("内置基准 ID 重复: %s", b.ID)
		}
		seen[b.ID] = true
		out = append(out, b)
	}
	if len(out) != BuiltinCount {
		return nil, fmt.Errorf("内置基准应为 11 份，实测 %d", len(out))
	}
	return out, nil
}

// builtinFile 读取内嵌文件并校验 sha256 清单；不符/缺失返回 ok=false。
func builtinFile(name string) ([]byte, bool) {
	want, ok := builtinSHA256[name]
	if !ok {
		return nil, false
	}
	raw, err := builtinFS.ReadFile(builtinDir + "/" + name)
	if err != nil {
		return nil, false
	}
	if hashHex(raw) != want {
		return nil, false
	}
	return raw, true
}

// clone 返回基准的深拷贝：切片、可空 Conditions 指针（temperature/top_p/stream/
// max_tokens/system_injected/tools_injected）与 CollectedAt 都复制，避免调用方改动污染
// 内嵌缓存（即使当前内置值为 nil，公开不可变性不能因将来加入已知值而破）。
func (b Baseline) clone() Baseline {
	c := b
	if b.RawNumbers != nil {
		c.RawNumbers = append([]int(nil), b.RawNumbers...)
	}
	if b.Conditions.UnknownFields != nil {
		c.Conditions.UnknownFields = append([]string(nil), b.Conditions.UnknownFields...)
	}
	c.Conditions.Temperature = cloneFloatPtr(b.Conditions.Temperature)
	c.Conditions.TopP = cloneFloatPtr(b.Conditions.TopP)
	c.Conditions.Stream = cloneBoolPtr(b.Conditions.Stream)
	c.Conditions.MaxTokens = cloneIntPtr(b.Conditions.MaxTokens)
	c.Conditions.SystemInjected = cloneBoolPtr(b.Conditions.SystemInjected)
	c.Conditions.ToolsInjected = cloneBoolPtr(b.Conditions.ToolsInjected)
	if b.CollectedAt != nil {
		t := *b.CollectedAt
		c.CollectedAt = &t
	}
	return c
}

func cloneFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAll(bs []Baseline) []Baseline {
	out := make([]Baseline, len(bs))
	for i, b := range bs {
		out[i] = b.clone()
	}
	return out
}
