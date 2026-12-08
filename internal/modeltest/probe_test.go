package modeltest

import (
	"testing"

	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// chat/completions 的 message.content 可能是字符串，也可能是内容块数组，块类型
// 有 "text"（Chat 原生）和 "output_text"（Responses 风格转成 chat 回复时原样
// 出现）。漏认一种块，或者把数组当空样本，都会让一条正常回答被判成"没答"。
// 对应 AI-Infra-Guard 的 #843。
func TestProbeResponseReadsContentBlockList(t *testing.T) {
	text := func(s string) *string { return &s }
	cases := []struct {
		name string
		msg  *transformermodel.Message
		want string
	}{
		{
			name: "字符串形态保持原样",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{Content: text("  42 7 13 "), MultipleContent: []transformermodel.MessageContentPart{
					{Type: "text", Text: text("块里的字不该和字符串同时算")},
				}},
			},
			want: "42 7 13",
		},
		{
			name: "text 块按原序拼接",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "text", Text: text("1 2 3 ")},
					{Type: "text", Text: text("4 5 6")},
				}},
			},
			want: "1 2 3 4 5 6",
		},
		{
			name: "output_text 块按原序拼接",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "output_text", Text: text("7 8 ")},
					{Type: "output_text", Text: text("9")},
				}},
			},
			want: "7 8 9",
		},
		{
			name: "两种块混排时仍按数组顺序拼接",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "output_text", Text: text("a")},
					{Type: "text", Text: text("b")},
					{Type: "output_text", Text: text("c")},
				}},
			},
			want: "abc",
		},
		{
			name: "缺省类型块按 text 计（上游 block.get(type, 'text')）",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Text: text("13 14 ")},
					{Type: "text", Text: text("15")},
				}},
			},
			want: "13 14 15",
		},
		{
			name: "非文本块跳过、空文本块不占位",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "image_url", ImageURL: &transformermodel.ImageURL{URL: "data:image/png;base64,AA"}},
					{Type: "text"},
					{Type: "thinking", Text: text("块类型是思考，不算正文")},
					{Type: "text", Text: text("11 12")},
				}},
			},
			want: "11 12",
		},
		{
			name: "只有图片块时正文为空",
			msg: &transformermodel.Message{
				Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
					{Type: "image_url", ImageURL: &transformermodel.ImageURL{URL: "data:image/png;base64,AA"}},
				}},
			},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := ProbeResponseFrom(&transformermodel.InternalLLMResponse{
				Choices: []transformermodel.Choice{{Message: tc.msg}},
			})
			if out.Content != tc.want {
				t.Fatalf("Content = %q, want %q", out.Content, tc.want)
			}
		})
	}
}

// 流式回复落在 Delta 上，数组形态在那里同样要按原序读出来——否则流式渠道的
// 指纹/取值分布探针会一路采空。
func TestProbeResponseReadsDeltaContentBlockList(t *testing.T) {
	part := func(kind, text string) transformermodel.MessageContentPart {
		value := text
		return transformermodel.MessageContentPart{Type: kind, Text: &value}
	}
	out := ProbeResponseFrom(&transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{Delta: &transformermodel.Message{
			Content: transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{
				part("text", "201 "),
				part("output_text", "202"),
			}},
		}}},
	})
	if out.Content != "201 202" {
		t.Fatalf("Content = %q, want %q", out.Content, "201 202")
	}
	if out.ContentFromReasoning {
		t.Fatal("正文来自内容块数组，不是思维链回落")
	}
}

// 数组形态里读不到正文时，思维链回落与来源标记必须照旧生效：两块逻辑都在
// ProbeResponseFrom 里，改动正文提取不能把回落路径挡掉。
func TestProbeResponseBlockListStillFallsBackToReasoning(t *testing.T) {
	reasoning := "思考全文"
	out := ProbeResponseFrom(&transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{Message: &transformermodel.Message{
			Content:          transformermodel.MessageContent{MultipleContent: []transformermodel.MessageContentPart{{Type: "image_url"}}},
			ReasoningContent: &reasoning,
		}}},
	})
	if out.Content != reasoning {
		t.Fatalf("Content = %q, want reasoning 回落", out.Content)
	}
	if !out.ContentFromReasoning {
		t.Fatal("回落进 Content 时必须标 ContentFromReasoning=true")
	}
}
