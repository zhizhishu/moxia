package relay

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// geminiImageEditInputs converts the existing OpenAI Images edits input surface into
// Gemini image parts. Generations do not enter this path, so their wire shape stays
// unchanged. The body cache already enforces the configurable media upload limit.
func geminiImageEditInputs(isMultipart bool, bc *bodycache.BodyCache, boundary string, payload map[string]any, modelNames ...string) (map[string]any, []*transformerModel.GeminiPart, error) {
	modelName := stringFromPayload(payload, "model")
	if len(modelNames) > 0 && modelNames[0] != "" {
		modelName = modelNames[0]
	}
	if !isMultipart {
		if payload == nil {
			return nil, nil, errors.New("nil image edit payload")
		}
		parts, err := geminiImageEditJSONParts(payload)
		if err != nil {
			return nil, nil, err
		}
		var mask *transformerModel.GeminiPart
		if v := payload["mask"]; v != nil {
			if !transformerModel.IsNanoBanana3(modelName) {
				return nil, nil, errors.New("this model does not support masks")
			}
			masks, err := geminiImageEditJSONParts(map[string]any{"image": v})
			if err != nil {
				return nil, nil, err
			}
			mask = masks[0]
		}
		parts, err = geminiReferenceParts(parts, mask, modelName)
		return payload, parts, err
	}
	if bc == nil {
		return nil, nil, errors.New("missing multipart image body")
	}
	reader, err := bc.NewReader()
	if err != nil {
		return nil, nil, err
	}
	defer reader.Close()

	parsed := make(map[string]any)
	parts := make([]*transformerModel.GeminiPart, 0, 2)
	var mask *transformerModel.GeminiPart
	mr := multipart.NewReader(reader, boundary)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("parse image edit multipart: %w", err)
		}
		name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(part.FormName())), "[]")
		if name == "mask" && mask != nil {
			_ = part.Close()
			return nil, nil, errors.New("only one mask is allowed")
		}
		if name == "image" || name == "images" || name == "mask" {
			if len(parts) >= 16 {
				_ = part.Close()
				return nil, nil, errors.New("too many source images (maximum 16)")
			}
			raw, readErr := io.ReadAll(part)
			if closeErr := part.Close(); readErr == nil {
				readErr = closeErr
			}
			if readErr != nil {
				return nil, nil, fmt.Errorf("read source image: %w", readErr)
			}
			if len(raw) == 0 {
				return nil, nil, errors.New("source image is empty")
			}
			imageType := strings.TrimSpace(part.Header.Get("Content-Type"))
			if idx := strings.IndexByte(imageType, ';'); idx >= 0 {
				imageType = imageType[:idx]
			}
			if !strings.HasPrefix(strings.ToLower(imageType), "image/") {
				imageType = mime.TypeByExtension(strings.ToLower(filepath.Ext(part.FileName())))
			}
			if !strings.HasPrefix(strings.ToLower(imageType), "image/") {
				imageType = http.DetectContentType(raw)
			}
			if !strings.HasPrefix(strings.ToLower(imageType), "image/") {
				return nil, nil, errors.New("source file is not an image")
			}
			img := &transformerModel.GeminiPart{InlineData: &transformerModel.GeminiBlob{
				MimeType: imageType, Data: base64.StdEncoding.EncodeToString(raw),
			}}
			if name == "mask" {
				mask = img
			} else {
				parts = append(parts, img)
			}
			continue
		}
		// Only scalar editing controls are needed. Large files are handled in
		// the branch above; a malformed multi-megabyte form field is rejected.
		raw, readErr := io.ReadAll(io.LimitReader(part, 64*1024+1))
		_ = part.Close()
		if readErr != nil {
			return nil, nil, readErr
		}
		if len(raw) > 64*1024 {
			return nil, nil, errors.New("image edit field is too large")
		}
		switch name {
		case "imageconfig":
			name = "image_config"
		case "imagesize":
			name = "image_size"
		case "aspectratio":
			name = "aspect_ratio"
		case "extrabody":
			name = "extra_body"
		}
		if name == "image_config" || name == "extra_body" {
			var nested map[string]any
			if err := json.Unmarshal(raw, &nested); err != nil {
				return nil, nil, fmt.Errorf("invalid %s JSON: %w", name, err)
			}
			parsed[name] = nested
		} else if name != "" {
			parsed[name] = string(raw)
		}
	}
	if len(parts) == 0 {
		return nil, nil, errors.New("image edit requires at least one source image")
	}
	if modelName == "" {
		modelName = stringFromPayload(parsed, "model")
	}
	parts, err = geminiReferenceParts(parts, mask, modelName)
	return parsed, parts, err
}

func geminiImageEditJSONParts(payload map[string]any) ([]*transformerModel.GeminiPart, error) {
	refs := make([]any, 0, 2)
	if v, ok := payload["image"]; ok {
		refs = append(refs, v)
	}
	if v, ok := payload["images"]; ok {
		switch arr := v.(type) {
		case []any:
			refs = append(refs, arr...)
		default:
			refs = append(refs, arr)
		}
	}
	if len(refs) == 0 {
		return nil, errors.New("image edit requires at least one source image")
	}
	if len(refs) > 16 {
		return nil, errors.New("too many source images (maximum 16)")
	}
	parts := make([]*transformerModel.GeminiPart, 0, len(refs))
	for _, ref := range refs {
		var source string
		switch v := ref.(type) {
		case string:
			source = v
		case map[string]any:
			if _, hasFileID := v["file_id"]; hasFileID {
				return nil, errors.New("Gemini image edits require image data, not OpenAI file_id")
			}
			switch imageURL := v["image_url"].(type) {
			case string:
				source = imageURL
			case map[string]any:
				source, _ = imageURL["url"].(string)
			}
		}
		dataURL := xurl.ParseDataURL(strings.TrimSpace(source))
		if dataURL == nil || !dataURL.IsBase64 || !strings.HasPrefix(strings.ToLower(dataURL.MediaType), "image/") {
			return nil, errors.New("Gemini image edits require a base64 image data URL or multipart image file")
		}
		if _, err := base64.StdEncoding.DecodeString(dataURL.Data); err != nil {
			return nil, fmt.Errorf("invalid base64 source image: %w", err)
		}
		parts = append(parts, &transformerModel.GeminiPart{InlineData: &transformerModel.GeminiBlob{
			MimeType: dataURL.MediaType, Data: dataURL.Data,
		}})
	}
	return parts, nil
}

func geminiReferenceParts(parts []*transformerModel.GeminiPart, mask *transformerModel.GeminiPart, name string) ([]*transformerModel.GeminiPart, error) {
	if !transformerModel.IsNanoBanana3(name) {
		if mask != nil {
			return nil, errors.New("this model does not support masks")
		}
		return parts, nil
	}
	if len(parts) > 14 {
		return nil, errors.New("too many source images (maximum 14)")
	}
	if mask == nil {
		return parts, nil
	}
	if len(parts) != 1 {
		return nil, errors.New("masked edits require one base image and one mask")
	}
	if err := validateGeminiBinaryMask(parts[0], mask); err != nil {
		return nil, err
	}
	parts[0].ImageMetadata = &transformerModel.GeminiImageMetadata{ReferenceType: "BASE_IMAGE"}
	mask.ImageMetadata = &transformerModel.GeminiImageMetadata{ReferenceType: "MASK"}
	return append(parts, mask), nil
}

// Inspect headers before allocating pixels. Never re-encode client images.
func validateGeminiBinaryMask(base, mask *transformerModel.GeminiPart) error {
	reader := func(p *transformerModel.GeminiPart) io.Reader {
		return base64.NewDecoder(base64.StdEncoding, strings.NewReader(p.InlineData.Data))
	}
	a, _, err := image.DecodeConfig(reader(base))
	if err != nil || a.Width > 2048 || a.Height > 2048 {
		return errors.New("masked edits require a readable base image of at most 2K")
	}
	b, err := png.DecodeConfig(reader(mask))
	if err != nil || a.Width != b.Width || a.Height != b.Height {
		return errors.New("mask must be a PNG matching the base image dimensions")
	}
	img, err := png.Decode(reader(mask))
	if err != nil {
		return errors.New("invalid PNG mask")
	}
	// Binary alpha masks can carry arbitrary RGB, while an opaque mask must be
	// black/white. Reject soft alpha or greyscale gradients, do not threshold them.
	alpha, mono := false, true
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			r, g, bl, al := img.At(x, y).RGBA()
			if al != 0 && al != 65535 {
				return errors.New("mask alpha must be binary")
			}
			alpha = alpha || al == 0
			mono = mono && r == g && g == bl && (r == 0 || r == 65535)
		}
	}
	if !alpha && !mono {
		return errors.New("opaque mask pixels must be black or white")
	}
	return nil
}
func geminiImageConfigFromImagesPayload(payload map[string]any) *transformerModel.GeminiImageConfig {
	cfg := &transformerModel.GeminiImageConfig{
		AspectRatio: geminiAspectRatioFromImagePayload(payload),
		ImageSize:   geminiImageSizeFromImagesPayload(payload),
	}
	if cfg.AspectRatio == "" && cfg.ImageSize == "" {
		return nil
	}
	return cfg
}

// geminiImagesImageConfig 取客户端写的 image_config。
//
// 认三种写法：顶层 image_config / imageConfig 对象；JSON 请求里把它写成字符串的；
// new-api 风格的 extra_body.google.image_config。认不出来返回 nil。
func geminiImagesImageConfig(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	for _, key := range []string{"image_config", "imageConfig"} {
		switch v := payload[key].(type) {
		case map[string]any:
			return v
		case string:
			var parsed map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(v)), &parsed); err == nil && parsed != nil {
				return parsed
			}
		}
	}
	if extra, ok := payload["extra_body"].(map[string]any); ok {
		if google, ok := extra["google"].(map[string]any); ok {
			for _, key := range []string{"image_config", "imageConfig"} {
				if cfg, ok := google[key].(map[string]any); ok {
					return cfg
				}
			}
		}
	}
	return nil
}

func geminiImageOption(payload map[string]any, keys ...string) string {
	for _, src := range []map[string]any{geminiImagesImageConfig(payload), payload} {
		for _, k := range keys {
			if s := strings.TrimSpace(stringFromPayload(src, k)); s != "" {
				return s
			}
		}
	}
	return ""
}
func applyGeminiImageControls(r *transformerModel.GeminiGenerateContentRequest, name string, p map[string]any) error {
	if !transformerModel.IsNanoBanana3(name) {
		return r.ValidateImageRequest(name)
	}
	cfg := r.GenerationConfig.ImageConfig
	if cfg == nil {
		cfg = &transformerModel.GeminiImageConfig{}
	}
	opt := func(keys ...string) string { return geminiImageOption(p, keys...) }
	if v := opt("image_size", "imageSize"); v != "" {
		if normalized := transformerModel.NormalizeGeminiImageSize(v); normalized != "" {
			cfg.ImageSize = normalized
		} else {
			return errors.New("unsupported image_size")
		}
		if _, _, px := transformerModel.ParseImagePixelSize(cfg.ImageSize); px {
			cfg.AspectRatio = geminiExplicitAspectRatioFromImagesPayload(p)
		}
	} else if v := opt("size"); v != "" {
		if w, h, px := transformerModel.ParseImagePixelSize(v); px && w >= 512 && w <= 2048 && h >= 512 && h <= 2048 {
			cfg.ImageSize = transformerModel.NormalizeGeminiImageSize(v)
			cfg.AspectRatio = geminiExplicitAspectRatioFromImagesPayload(p)
		}
	}
	cfg.Background = strings.ToUpper(opt("background"))
	cfg.Task = strings.ToUpper(opt("task"))
	cfg.PersonGeneration = opt("person_generation", "personGeneration")
	cfg.ProminentPeople = opt("prominent_people", "prominentPeople")
	nested := geminiImagesImageConfig(p)
	options, _ := nested["imageOutputOptions"].(map[string]any)
	if options == nil {
		options, _ = nested["image_output_options"].(map[string]any)
	}
	mimeType := opt("output_format")
	if v := stringFromPayload(options, "mimeType"); v != "" {
		mimeType = v
	}
	switch strings.ToLower(mimeType) {
	case "png":
		mimeType = "image/png"
	case "jpg", "jpeg", "image/jpg":
		mimeType = "image/jpeg"
	case "webp":
		mimeType = "image/webp"
	case "svg":
		mimeType = "image/svg+xml"
	}
	quality := opt("output_compression")
	if v := stringFromPayload(options, "compressionQuality"); v != "" {
		quality = v
	}
	if mimeType != "" || quality != "" {
		o := &transformerModel.GeminiImageOutputOptions{MimeType: mimeType}
		if quality != "" {
			n, err := strconv.Atoi(quality)
			if err != nil {
				return errors.New("invalid output_compression")
			}
			o.CompressionQuality = &n
		}
		cfg.ImageOutputOptions = o
	}
	if *cfg != (transformerModel.GeminiImageConfig{}) {
		r.GenerationConfig.ImageConfig = cfg
	}
	if cfg.Task != "UPSCALE" {
		level := strings.ToUpper(opt("thinking_level", "thinkingLevel"))
		switch level {
		case "", "MINIMAL", "MEDIUM", "HIGH":
		default:
			return errors.New("invalid thinking_level")
		}
		val, ok := p["include_thoughts"]
		if level != "" || ok {
			t := &transformerModel.GeminiThinkingConfig{ThinkingLevel: level}
			if ok {
				v, err := strconv.ParseBool(fmt.Sprint(val))
				if err != nil {
					return errors.New("invalid include_thoughts")
				}
				t.IncludeThoughts, t.IncludeThoughtsPresent = v, true
			}
			r.GenerationConfig.ThinkingConfig = t
		}
	}
	if v, ok := p["google_search"]; ok {
		var search json.RawMessage
		switch g := v.(type) {
		case map[string]any:
			search, _ = json.Marshal(g)
		default:
			enabled, err := strconv.ParseBool(fmt.Sprint(v))
			if err != nil {
				return errors.New("invalid google_search")
			}
			if enabled {
				search = json.RawMessage("{}")
			}
		}
		if len(search) > 0 {
			r.Tools = append(r.Tools, &transformerModel.GeminiTool{GoogleSearch: search})
		}
	}
	return r.ValidateImageRequest(name)
}

type geminiInputError string

func (e geminiInputError) Error() string { return string(e) }

// A locally invalid image request must not penalize the channel, trigger another
// generation or be returned as a 502. No provider body, path or key is exposed.
func geminiImageBadRequest(c *gin.Context, err error) (int, bool, *imagesUsage, string, error) {
	message := "invalid image edit inputs; check the image, mask and size"
	var safe geminiInputError
	if errors.As(err, &safe) {
		message = safe.Error()
	}
	c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "code": "invalid_image_parameters", "message": message}})
	return http.StatusBadRequest, true, nil, "", err
}
