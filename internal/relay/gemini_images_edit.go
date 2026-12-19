package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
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
)

// geminiImageEditInputs converts the existing OpenAI Images edits input surface into
// Gemini image parts. Generations do not enter this path, so their wire shape stays
// unchanged. The body cache already enforces the configurable media upload limit.
func geminiImageEditInputs(isMultipart bool, bc *bodycache.BodyCache, boundary string, payload map[string]any, modelNames ...string) (map[string]any, []*transformerModel.GeminiPart, error) {
	return geminiImageEditInputsWithContext(context.Background(), isMultipart, bc, boundary, payload, modelNames...)
}

func geminiImageEditInputsWithContext(ctx context.Context, isMultipart bool, bc *bodycache.BodyCache, boundary string, payload map[string]any, modelNames ...string) (map[string]any, []*transformerModel.GeminiPart, error) {
	modelName := stringFromPayload(payload, "model")
	if len(modelNames) > 0 && modelNames[0] != "" {
		modelName = modelNames[0]
	}
	if !isMultipart {
		parts, err := geminiEditSourceParts(ctx, payload, modelName, fetchVerifiedPublicImage, maxDownloadedImageBytes)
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

func geminiDisplaySize(raw []byte) (int, int, bool) {
	if len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		return geminiWebPDimensions(raw)
	}
	if len(raw) >= 13 && (string(raw[:6]) == "GIF87a" || string(raw[:6]) == "GIF89a") {
		return int(binary.LittleEndian.Uint16(raw[6:8])), int(binary.LittleEndian.Uint16(raw[8:10])), true
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || (format != "png" && format != "jpeg") {
		return 0, 0, false
	}
	if format == "jpeg" {
		orientation, ok := geminiJPEGOrientation(raw)
		if !ok {
			return 0, 0, false
		}
		if orientation >= 5 {
			return cfg.Height, cfg.Width, true
		}
	}
	return cfg.Width, cfg.Height, true
}

// These fields describe the displayed canvas; no pixel or full-frame allocation.
func geminiWebPDimensions(raw []byte) (int, int, bool) {
	end := int64(binary.LittleEndian.Uint32(raw[4:8])) + 8
	if end < 20 || end > int64(len(raw)) {
		return 0, 0, false
	}
	size := int64(binary.LittleEndian.Uint32(raw[16:20]))
	if size > end-20 {
		return 0, 0, false
	}
	d := raw[20 : 20+int(size)]
	switch string(raw[12:16]) {
	case "VP8X":
		if len(d) != 10 {
			break
		}
		u24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
		return 1 + u24(d[4:7]), 1 + u24(d[7:10]), true
	case "VP8L":
		if len(d) < 5 || d[0] != 0x2f || d[4]>>5 != 0 {
			break
		}
		bits := binary.LittleEndian.Uint32(d[1:5])
		return 1 + int(bits&0x3fff), 1 + int((bits>>14)&0x3fff), true
	case "VP8 ":
		if len(d) < 10 || d[0]&1 != 0 || !bytes.Equal(d[3:6], []byte{0x9d, 1, 0x2a}) {
			break
		}
		return int(binary.LittleEndian.Uint16(d[6:8]) & 0x3fff), int(binary.LittleEndian.Uint16(d[8:10]) & 0x3fff), true
	}
	return 0, 0, false
}

func geminiExifOrientation(tiff []byte) (int, bool) {
	if len(tiff) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, false
	}
	p := int64(order.Uint32(tiff[4:8]))
	if order.Uint16(tiff[2:4]) != 42 || p < 8 || p > int64(len(tiff))-2 {
		return 0, false
	}
	count := int64(order.Uint16(tiff[p:]))
	p += 2
	if count*12+4 > int64(len(tiff))-p {
		return 0, false
	}
	orientation := 0
	for i := int64(0); i < count; i++ {
		v := tiff[p+i*12 : p+(i+1)*12]
		if order.Uint16(v) != 0x0112 {
			continue
		}
		o := int(order.Uint16(v[8:10]))
		if orientation != 0 || order.Uint16(v[2:]) != 3 || order.Uint32(v[4:]) != 1 || o < 1 || o > 8 {
			return 0, false
		}
		orientation = o
	}
	return orientation, true
}

func geminiImageRequestBodyAndURL(baseURL, modelName, key string, payload map[string]any, prompt string) ([]byte, string, error) {
	return geminiImageRequestBodyAndURLWithInput(baseURL, modelName, key, payload, prompt, nil)
}
