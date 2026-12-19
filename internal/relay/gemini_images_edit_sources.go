package relay

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

type geminiImageFetcher func(context.Context, string, int) (fetchedImageBytes, error)

type geminiEditSource struct {
	url  string
	raw  []byte
	part *transformerModel.GeminiPart
}

func geminiImageEditJSONParts(payload map[string]any) ([]*transformerModel.GeminiPart, error) {
	return geminiEditSourceParts(context.Background(), payload, stringFromPayload(payload, "model"), fetchVerifiedPublicImage, maxDownloadedImageBytes)
}

// Preflight all reference shapes and inline data before resolving the first URL.
func geminiEditSourceParts(ctx context.Context, payload map[string]any, modelName string, fetch geminiImageFetcher, limit int) ([]*transformerModel.GeminiPart, error) {
	prepCtx, cancel := context.WithTimeout(ctx, imagePrepTotalTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var refs []any
	if v, ok := payload["image"]; ok {
		refs = append(refs, v)
	}
	if v, ok := payload["images"]; ok {
		if arr, ok := v.([]any); ok {
			if len(arr) > 16 {
				return nil, geminiInputError("too many source images (maximum 16)")
			}
			refs = append(refs, arr...)
		} else {
			refs = append(refs, v)
		}
	}
	if len(refs) == 0 {
		return nil, geminiInputError("image edit requires at least one source image")
	}
	if len(refs) > 16 {
		return nil, geminiInputError("too many source images (maximum 16)")
	}
	nb3 := transformerModel.IsNanoBanana3(modelName)
	if nb3 && len(refs) > 14 {
		return nil, geminiInputError("too many source images (maximum 14)")
	}
	mask := payload["mask"] != nil
	if mask {
		if !nb3 {
			return nil, geminiInputError("this model does not support masks")
		}
		if len(refs) != 1 {
			return nil, geminiInputError("masked edits require one base image and one mask")
		}
		refs = append(refs, payload["mask"])
	}
	sources := make([]geminiEditSource, len(refs))
	label := func(i int) string {
		if mask && i == len(refs)-1 {
			return "mask"
		}
		return fmt.Sprintf("source image #%d", i+1)
	}
	available := limit
	for i, ref := range refs {
		s, err := parseGeminiEditSource(ref, available, label(i))
		if err != nil {
			return nil, err
		}
		available -= len(s.raw)
		sources[i] = s
	}
	remaining := available // Inline bytes were charged during preflight, including inputs after a URL.
	parts := make([]*transformerModel.GeminiPart, 0, len(sources))
	for i := range sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if prepCtx.Err() != nil {
			return nil, geminiInputError("image preparation timed out")
		}
		s := &sources[i]
		if s.url != "" {
			if remaining <= 0 {
				return nil, sourceSizeError(label(i))
			}
			got, err := fetch(prepCtx, s.url, remaining)
			switch {
			case ctx.Err() != nil:
				return nil, ctx.Err()
			case errors.Is(err, errImageDownloadTooLarge), len(got.Raw) > remaining:
				return nil, sourceSizeError(label(i))
			case err != nil || len(got.Raw) == 0:
				return nil, geminiInputError(label(i) + " could not be fetched or is not a valid raster image")
			}
			s.raw = got.Raw
			s.part = geminiEditBlob(got.MimeType, base64.StdEncoding.EncodeToString(s.raw))
			remaining -= len(s.raw)
		}
		parts = append(parts, s.part)
	}
	if !mask {
		return parts, nil
	}
	if sources[1].url != "" {
		if err := validateRemoteGeminiMask(sources[0].raw, sources[1].raw); err != nil {
			return nil, err
		}
		markGeminiMaskParts(parts[0], parts[1])
		return parts, nil
	}
	parts, err := geminiReferenceParts(parts[:1], parts[1], modelName)
	if err != nil {
		return nil, geminiInputError(err.Error())
	} // only fixed local mask diagnostics
	return parts, nil
}

func geminiEditBlob(mime, data string) *transformerModel.GeminiPart {
	return &transformerModel.GeminiPart{InlineData: &transformerModel.GeminiBlob{MimeType: mime, Data: data}}
}

func sourceSizeError(label string) error {
	return geminiInputError(label + " exceeds the combined 32 MiB image limit")
}

func parseGeminiEditSource(ref any, available int, label string) (geminiEditSource, error) {
	var s geminiEditSource
	var raw string
	switch v := ref.(type) {
	case string:
		raw = v
	case map[string]any:
		if _, has := v["file_id"]; has {
			return s, geminiInputError(label + ": OpenAI file_id is not supported")
		}
		switch u := v["image_url"].(type) {
		case string:
			raw = u
		case map[string]any:
			if _, has := u["file_id"]; has {
				return s, geminiInputError(label + ": OpenAI file_id is not supported")
			}
			raw, _ = u["url"].(string)
		}
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		d := xurl.ParseDataURL(raw)
		if d == nil || !d.IsBase64 || !strings.HasPrefix(strings.ToLower(d.MediaType), "image/") {
			return s, geminiInputError(label + " requires a base64 image data URL")
		}
		bytes, err := io.ReadAll(io.LimitReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(d.Data)), int64(available)+1))
		if len(bytes) > available {
			return s, sourceSizeError(label)
		}
		if err != nil || len(bytes) == 0 {
			return s, geminiInputError(label + " contains invalid or empty base64 image data")
		}
		s.raw, s.part = bytes, geminiEditBlob(d.MediaType, d.Data)
		return s, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return s, geminiInputError(label + " requires a base64 image data URL or a public HTTP(S) image URL")
	}
	s.url = raw
	return s, nil
}

// Called after DecodeConfig. Pixel RGBA alone cannot distinguish an opaque
// alpha channel or an unused indexed transparency entry from a true hard mask.
func geminiPNGHasTransparency(raw []byte) bool {
	if len(raw) < 33 || raw[25] == 4 || raw[25] == 6 {
		return true
	}
	for i := 8; len(raw)-i >= 12; {
		n := int64(binary.BigEndian.Uint32(raw[i:]))
		if n > int64(len(raw)-i-12) {
			return true
		}
		switch string(raw[i+4 : i+8]) {
		case "tRNS":
			return true
		case "IDAT":
			return false
		}
		i += int(n) + 12
	}
	return true
}

func checkGeminiEditClass(parts []*transformerModel.GeminiPart, nb3 bool) error {
	if !nb3 && len(parts) > 1 && parts[len(parts)-1].ImageMetadata != nil && parts[len(parts)-1].ImageMetadata.ReferenceType == "MASK" {
		return geminiInputError("this model does not support masks")
	}
	if nb3 && len(parts) > 14 {
		return geminiInputError("too many source images (maximum 14)")
	}
	return nil
}
