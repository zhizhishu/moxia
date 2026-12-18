package batchimage

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// JSONL 的构建与解析——两家上游（Gemini 开发者 API / Vertex）共用同一套行格式，
// 差别只在"这行交给谁"。所以它单独成文件，不放任何一个 provider 里。
//
// 【行格式】每行一个 JSON 对象：
//
//	{"key":"<custom_id>","request":{"contents":[...],"generationConfig":{...}}}
//
// `key` 字段是**结果回填的唯一凭据**：上游不保证结果行的顺序与输入一致（官方
// issue 里明确有乱序 bug），所以绝不按行号对，一律按 key 回填。
//
// 【为什么不支持"一行多图"以外的形状】批处理生图的任务就是"给个 prompt 画图"。
// 把 chat 的完整多轮 / 工具 / 系统提示那套搬进来，会让这个文件变成一个半吊子
// chat 请求构造器，而正确的做法是将来单独做通用批处理，不是让这一个长歪。

// jsonlGenerationConfig 是 Gemini 的生成参数。字段名按上游文档逐字照抄，
// 大小写错了上游不报错、只是静默不生效，这比报错难查得多。
type jsonlGenerationConfig struct {
	ResponseModalities []string        `json:"responseModalities,omitempty"`
	ResponseMimeType   string          `json:"responseMimeType,omitempty"`
	CandidateCount     int             `json:"candidateCount,omitempty"`
	ImageConfig        *jsonlImageConf `json:"imageConfig,omitempty"`
}

// jsonlImageConf 是图片尺寸/比例的配置位。
type jsonlImageConf struct {
	Task        string `json:"task,omitempty"`
	AspectRatio string `json:"aspectRatio,omitempty"`
	ImageSize   string `json:"imageSize,omitempty"`
}

// jsonlPart 是 contents[].parts[] 里的一项。四种形态互斥（见 batchImagePart）。
type jsonlPart struct {
	Text       string           `json:"text,omitempty"`
	InlineData *jsonlInlineData `json:"inlineData,omitempty"`
	FileData   *jsonlFileData   `json:"fileData,omitempty"`
}

// jsonlInlineData 是内联字节（base64）。
type jsonlInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// jsonlFileData 是上游文件引用。
type jsonlFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

// jsonlContent 是一条消息。
type jsonlContent struct {
	Role  string      `json:"role,omitempty"`
	Parts []jsonlPart `json:"parts"`
}

// jsonlRequest 是每行的 request 体。
type jsonlRequest struct {
	Contents         []jsonlContent         `json:"contents"`
	GenerationConfig *jsonlGenerationConfig `json:"generationConfig,omitempty"`
}

// jsonlLine 是一整行。
type jsonlLine struct {
	Key     string       `json:"key"`
	Request jsonlRequest `json:"request"`
}

// ReferenceImage 是一条子请求里附带的参考图。
//
// 二选一：Data（内联字节）或 FileURI（上游已有的文件引用）。两个都给或都不给都是
// 错误——静默挑一个会让客户端以为另一张也生效了。
type ReferenceImage struct {
	MimeType string
	Data     []byte
	FileURI  string
}

// SubmitItem 是构建 JSONL 需要的单条输入。
type SubmitItem struct {
	CustomID        string
	Prompt          string
	OutputCount     int
	ReferenceImages []ReferenceImage
}

// BuildRequest 是构建一整份 JSONL 需要的全部输入（批次级参数 + 逐条）。
type BuildRequest struct {
	Task             string
	Items            []SubmitItem
	ResponseMimeType string
	AspectRatio      string
	ImageSize        string
}

// maxReferenceImageBytes 是**单张**参考图的字节上限（解码后）。
//
// 参考图会以 base64 进 JSONL，base64 会放大 4/3，再乘上"每批 1000 条 × 14 张"，
// 一次提交理论上能到几百 GB —— 而构建 JSONL 是**整批在内存里拼**的。
// 所以条数与单张大小必须都有上限，只限条数挡不住"条数很少但每张巨大"。
const maxReferenceImageBytes = 8 << 20

// maxReferenceImagesPerItem 是单条子请求允许的参考图数量上限。
//
// 定这个数不是为了省事：Gemini 对单次请求的图片数量有上限，超了上游报错；
// 而这个错误要等批次跑起来才看到，用户已经等了几十分钟。**在提交时就拒绝**。
const maxReferenceImagesPerItem = 14

// BuildJSONL 把一批输入摊成上游要的 JSONL。
//
// 【严格校验，不做部分成功】任何一条不合法就整体拒绝并指出是哪一条：批处理是
// 异步的，一条坏行意味着几十分钟后整批里有一条莫名失败，用户还得自己猜是哪条。
// 提交那一刻报错，是唯一能让人立刻改正的时机。
func BuildJSONL(req BuildRequest) ([]byte, error) {
	if len(req.Items) == 0 {
		return nil, fmt.Errorf("batch image: no items to submit")
	}

	task := strings.ToUpper(strings.TrimSpace(req.Task))
	seen := make(map[string]struct{}, len(req.Items))
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	// 关掉 HTML 转义：prompt 里的中文/引号原样交给上游，
	// 转义只会让 JSONL 变大且更难对照原始请求排查。
	encoder.SetEscapeHTML(false)

	for index, item := range req.Items {
		customID := strings.TrimSpace(item.CustomID)
		if customID == "" {
			return nil, fmt.Errorf("batch image: item #%d has empty custom_id", index+1)
		}
		if _, dup := seen[customID]; dup {
			// 重复 custom_id 会让结果回填指向错误的那一条，是**静默的数据错位**，
			// 比直接报错严重得多。
			return nil, fmt.Errorf("batch image: duplicate custom_id %q", customID)
		}
		seen[customID] = struct{}{}

		prompt := strings.TrimSpace(item.Prompt)
		if task == "UPSCALE" && len(item.ReferenceImages) == 0 {
			return nil, fmt.Errorf("batch image: UPSCALE requires a reference image for item %q", customID)
		}
		if prompt == "" && task != "UPSCALE" {
			return nil, fmt.Errorf("batch image: item %q has empty prompt", customID)
		}
		if item.OutputCount < 0 {
			return nil, fmt.Errorf("batch image: item %q has negative output_count", customID)
		}
		for _, image := range item.ReferenceImages {
			if len(image.Data) > maxReferenceImageBytes {
				return nil, fmt.Errorf("batch image: item %q has a %d byte reference image, at most %d allowed",
					customID, len(image.Data), maxReferenceImageBytes)
			}
		}
		if len(item.ReferenceImages) > maxReferenceImagesPerItem {
			return nil, fmt.Errorf("batch image: item %q has %d reference images, at most %d allowed",
				customID, len(item.ReferenceImages), maxReferenceImagesPerItem)
		}

		parts := make([]jsonlPart, 0, len(item.ReferenceImages)+1)
		if prompt != "" {
			parts = append(parts, jsonlPart{Text: prompt})
		}
		for imageIndex, image := range item.ReferenceImages {
			part, err := buildReferencePart(customID, imageIndex, image)
			if err != nil {
				return nil, err
			}
			parts = append(parts, part)
		}

		config := &jsonlGenerationConfig{
			// 生图必须显式要 IMAGE，否则上游按纯文本回，回来一张图都没有。
			ResponseModalities: []string{"TEXT", "IMAGE"},
			// 单位契约（batchImageOutputsPerItem）：一条子项固定只要 1 张，**总是显式写出**。
			// 不写出去等于让上游自己定：默认多张的模型会一次回好几张，而索引/交付/结算只认
			// 一条一张（历史任务行里还带着 >1 的旧 output_count，同样在这里夹成 1）。
			CandidateCount: batchImageOutputsPerItem,
		}
		if mime := strings.TrimSpace(req.ResponseMimeType); mime != "" {
			config.ResponseMimeType = mime
		}
		if task != "" || strings.TrimSpace(req.AspectRatio) != "" || strings.TrimSpace(req.ImageSize) != "" {
			config.ImageConfig = &jsonlImageConf{
				Task:        task,
				AspectRatio: strings.TrimSpace(req.AspectRatio),
				ImageSize:   strings.TrimSpace(req.ImageSize),
			}
		}

		line := jsonlLine{
			Key: customID,
			Request: jsonlRequest{
				Contents: []jsonlContent{{
					// 角色显式写 user：不写时部分上游按 unknown 处理并拒绝。
					Role:  "user",
					Parts: parts,
				}},
				GenerationConfig: config,
			},
		}
		if err := encoder.Encode(line); err != nil {
			return nil, fmt.Errorf("batch image: encode item %q: %w", customID, err)
		}
	}
	return buf.Bytes(), nil
}

// buildReferencePart 把一张参考图变成 part，并校验"二选一"。
func buildReferencePart(customID string, index int, image ReferenceImage) (jsonlPart, error) {
	mime := strings.TrimSpace(image.MimeType)
	fileURI := strings.TrimSpace(image.FileURI)
	hasData := len(image.Data) > 0
	hasURI := fileURI != ""

	switch {
	case hasData && hasURI:
		return jsonlPart{}, fmt.Errorf(
			"batch image: item %q reference image #%d gives both data and file_uri; pick one",
			customID, index+1)
	case !hasData && !hasURI:
		return jsonlPart{}, fmt.Errorf(
			"batch image: item %q reference image #%d gives neither data nor file_uri",
			customID, index+1)
	case mime == "":
		return jsonlPart{}, fmt.Errorf(
			"batch image: item %q reference image #%d has empty mime_type", customID, index+1)
	}

	if hasData {
		return jsonlPart{InlineData: &jsonlInlineData{
			MimeType: mime,
			Data:     base64.StdEncoding.EncodeToString(image.Data),
		}}, nil
	}
	return jsonlPart{FileData: &jsonlFileData{
		MimeType: mime,
		FileURI:  fileURI,
	}}, nil
}

// truncateText 按**字节**安全截断，不切坏多字节字符。
func truncateText(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	// 从 limit 往回退，直到落在一个 UTF-8 字符边界上。
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut] + "..."
}
