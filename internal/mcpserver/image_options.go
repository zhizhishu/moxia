package mcpserver

import (
	"errors"
	"strings"

	"github.com/zhizhishu/moxia/internal/modelcatalog"
)

// Pointers preserve a caller's explicit zero/false. The enclosing strict
// decoder also rejects unknown keys inside this object.
type advancedImageArgs struct {
	FrameCount        *int   `json:"frame_count,omitempty"`
	FrameDurationMS   *int   `json:"frame_duration_ms,omitempty"`
	OutputCompression *int   `json:"output_compression,omitempty"`
	Moderation        string `json:"moderation,omitempty"`
	ThinkingLevel     string `json:"thinking_level,omitempty"`
	IncludeThoughts   *bool  `json:"include_thoughts,omitempty"`
	GoogleSearch      *bool  `json:"google_search,omitempty"`
	PersonGeneration  string `json:"person_generation,omitempty"`
	SafetyIdentifier  string `json:"safety_identifier,omitempty"`
}

func advancedSchema() map[string]any {
	props := map[string]any{
		"frame_count":        map[string]any{"type": "integer", "minimum": 2, "maximum": 16},
		"frame_duration_ms":  map[string]any{"type": "integer", "minimum": 20},
		"output_compression": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
	}
	for _, k := range []string{"moderation", "thinking_level", "person_generation", "safety_identifier"} {
		props[k] = map[string]any{"type": "string"}
	}
	for _, k := range []string{"include_thoughts", "google_search"} {
		props[k] = map[string]any{"type": "boolean"}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "properties": props}
}

func (in *imageInput) validateOptions(edit bool) error {
	if in.Task == "UPSCALE" && !edit {
		return errors.New("UPSCALE requires reference images; use edit_image")
	}
	if strings.EqualFold(in.Background, "transparent") && (strings.EqualFold(in.OutputFormat, "jpeg") || strings.EqualFold(in.OutputFormat, "jpg")) {
		return errors.New("transparent background requires an output format other than JPEG")
	}
	a := in.Advanced
	if a == nil {
		return nil
	}
	if a.OutputCompression != nil && (*a.OutputCompression < 0 || *a.OutputCompression > 100) {
		return errors.New("output_compression must be between 0 and 100")
	}
	if (a.FrameCount != nil || a.FrameDurationMS != nil) && !strings.EqualFold(in.OutputFormat, "gif") {
		return errors.New("frame options require output_format=gif")
	}
	if a.FrameCount != nil && (*a.FrameCount < 2 || *a.FrameCount > 16) {
		return errors.New("frame_count must be between 2 and 16")
	}
	if a.FrameDurationMS != nil && *a.FrameDurationMS < 20 {
		return errors.New("frame_duration_ms must be at least 20")
	}
	return nil
}

func validateKnownImageOptions(in *imageInput) error {
	// Only reject an option known not to work. Custom names may route to
	// providers with different capabilities, and still pass through the relay.
	model := strings.ToLower(strings.TrimPrefix(in.Model, "google/"))
	if in.Mask != nil && (model == "gemini-3.1-flash-image" || model == "gemini-3-pro-image" || model == "gemini-2.5-flash-image" || model == "gemini-nano-banana-2.1") {
		if caps, ok := modelcatalog.LookupImageCapabilities(in.Model); !ok || !caps.HardMask {
			return errors.New("this model does not support mask editing; omit mask or choose a mask-capable model")
		}
	}
	return nil
}

func (in *imageInput) optionFields() map[string]any {
	fields := map[string]any{}
	for k, v := range map[string]string{"image_size": in.ImageSize, "task": in.Task, "complexity": in.Complexity, "input_fidelity": in.InputFidelity} {
		if v != "" {
			fields[k] = v
		}
	}
	a := in.Advanced
	if a == nil {
		return fields
	}
	for k, v := range map[string]string{"moderation": a.Moderation, "thinking_level": a.ThinkingLevel, "person_generation": a.PersonGeneration, "safety_identifier": a.SafetyIdentifier} {
		if v != "" {
			fields[k] = v
		}
	}
	for k, v := range map[string]*int{"frame_count": a.FrameCount, "frame_duration_ms": a.FrameDurationMS, "output_compression": a.OutputCompression} {
		if v != nil {
			fields[k] = *v
		}
	}
	for k, v := range map[string]*bool{"include_thoughts": a.IncludeThoughts, "google_search": a.GoogleSearch} {
		if v != nil {
			fields[k] = *v
		}
	}
	return fields
}
