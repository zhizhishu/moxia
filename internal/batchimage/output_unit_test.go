package batchimage

import (
	"encoding/json"
	"strings"
	"testing"
)

// D-IMG-P2 的单位契约在**出站**这一侧的回归：一条子项固定只要 1 张图。
//
// 【为什么要盯原始 JSONL】只看解析后的结构看不出去掉了什么：candidateCount 带 omitempty，
// 没写出去时结构体里也是 0，测试照样能"通过"，而上游收到的是"由你决定几张"。所以这里逐字
// 检查发出去的这一行，并覆盖两种来源：
//   - 客户端没写 output_count（= 0，存量写法）：必须显式要 1 张；
//   - 历史任务行带着 >1 的旧 ImageCount：同样必须夹成 1 张（索引/交付/结算只认一条一张）。
func TestBuildJSONLAlwaysAsksForOneImagePerItem(t *testing.T) {
	cases := []struct {
		name        string
		outputCount int
	}{
		{"unspecified output_count", 0},
		{"explicit single image", 1},
		{"legacy multi image row", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jsonl, err := BuildJSONL(BuildRequest{Items: []SubmitItem{{
				CustomID:    "unit",
				Prompt:      "one image per item",
				OutputCount: tc.outputCount,
				ReferenceImages: []ReferenceImage{{
					MimeType: "image/png",
					Data:     []byte("ref"),
				}},
			}}})
			if err != nil {
				t.Fatalf("BuildJSONL: %v", err)
			}
			line := strings.TrimSpace(string(jsonl))
			if !strings.Contains(line, `"candidateCount"`) {
				t.Fatalf("outbound line omits candidateCount, so the upstream decides how many images to return: %s", line)
			}
			var decoded struct {
				Request struct {
					GenerationConfig struct {
						CandidateCount int `json:"candidateCount"`
					} `json:"generationConfig"`
				} `json:"request"`
			}
			if err := json.Unmarshal([]byte(line), &decoded); err != nil {
				t.Fatalf("decode line: %v", err)
			}
			if got := decoded.Request.GenerationConfig.CandidateCount; got != batchImageOutputsPerItem {
				t.Fatalf("candidateCount = %d, want %d (one image per item is the unit contract)",
					got, batchImageOutputsPerItem)
			}
		})
	}
}
