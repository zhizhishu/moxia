package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func markGeminiMaskParts(base, mask *transformerModel.GeminiPart) {
	base.ImageMetadata = &transformerModel.GeminiImageMetadata{ReferenceType: "BASE_IMAGE"}
	mask.ImageMetadata = &transformerModel.GeminiImageMetadata{ReferenceType: "MASK"}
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
	markGeminiMaskParts(parts[0], mask)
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

func validateRemoteGeminiMask(base, mask []byte) error {
	w, h, ok := geminiDisplaySize(base)
	if !ok || !geminiMaskSizeOK(w, h) {
		return geminiInputError("masked edits require a readable base image within 2048 pixels and 8:1")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(mask))
	if err != nil || !geminiMaskSizeOK(cfg.Width, cfg.Height) || w != cfg.Width || h != cfg.Height {
		return geminiInputError("remote mask must be a PNG matching the displayed base image dimensions")
	}
	if geminiPNGHasTransparency(mask) {
		return geminiInputError("remote mask PNG must not declare transparency")
	}
	img, err := png.Decode(bytes.NewReader(mask))
	if err != nil {
		return geminiInputError("invalid remote PNG mask")
	}
	white := false
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if a != 65535 || r != g || g != b || (r != 0 && r != 65535) {
				return geminiInputError("remote mask must contain only opaque black or white pixels")
			}
			white = white || r == 65535
		}
	}
	if !white {
		return geminiInputError("remote mask must contain a white editable pixel")
	}
	return nil
}

func geminiMaskSizeOK(w, h int) bool {
	return w > 0 && h > 0 && w <= 2048 && h <= 2048 && w <= 8*h && h <= 8*w
}

// Read APP1 before the scan. Conflicting or malformed EXIF must not silently
// turn into Orientation 1: a mask would then be applied to the wrong pixels.
func geminiJPEGOrientation(raw []byte) (int, bool) {
	orientation := 0
	for p := 2; p < len(raw); {
		if raw[p] != 0xff {
			return 0, false
		}
		for p < len(raw) && raw[p] == 0xff {
			p++
		}
		if p == len(raw) {
			return 0, false
		}
		marker := raw[p]
		p++
		if marker == 0xda || marker == 0xd9 {
			return max(1, orientation), true
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if len(raw)-p < 2 {
			return 0, false
		}
		n := int(binary.BigEndian.Uint16(raw[p:]))
		if n < 2 || n > len(raw)-p {
			return 0, false
		}
		d := raw[p+2 : p+n]
		p += n
		if marker != 0xe1 || !bytes.HasPrefix(d, []byte("Exif")) {
			continue
		}
		if len(d) < 6 || d[4] != 0 || d[5] != 0 {
			return 0, false
		}
		v, ok := geminiExifOrientation(d[6:])
		if !ok || (orientation != 0 && v != 0 && v != orientation) {
			return 0, false
		}
		if v != 0 {
			orientation = v
		}
	}
	return 0, false
}
