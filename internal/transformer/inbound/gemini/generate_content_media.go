package gemini

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// convertGeminiInlineData maps one Gemini inlineData blob onto the internal content
// part that carries it. It lives outside generate_content.go because that file
// already sits exactly at its legacy size cap.
//
// Classification (C-P0-3), by MIME type:
//
//	audio/*     -> input_audio (bytes + format suffix) — behaviour unchanged
//	image/*     -> image_url   (base64 data URL)       — behaviour unchanged
//	anything else -> file      (base64 data URL + MediaType), i.e. documents:
//	                application/pdf and every other non-image/non-audio MIME type
//
// Before this slice the non-audio branch emitted image_url for EVERY MIME type, so an
// inlineData application/pdf went to the next hop as an image and the document was
// lost. Documents now use the shared internal "file" carrier that the Anthropic
// document outbound and the Codex/OpenAI Responses input_file outbound already
// rebuild, so the bytes and their media type survive the trip.
// Reference: CLIProxyAPI-learning internal/translator/claude/gemini/
// claude_gemini_request.go claudeContentPartFromGeminiInlineData (image/ -> image
// block, application/ and text/ -> document block).
//
// The data URL keeps the source MIME verbatim (no lowercasing, no re-derivation), so a
// Gemini -> Gemini round trip re-emits the exact inlineData mimeType the client sent.
// A blob with no mimeType stays on the legacy image_url path: it carries nothing that
// would prove it is a document, and guessing a type would rewrite a request the
// previous build forwarded unchanged.
func convertGeminiInlineData(blob *model.GeminiBlob) model.MessageContentPart {
	lower := strings.ToLower(blob.MimeType)
	switch {
	case strings.HasPrefix(lower, "audio/"):
		return model.MessageContentPart{
			Type: "input_audio",
			Audio: &model.Audio{
				Format: strings.TrimPrefix(lower, "audio/"),
				Data:   blob.Data,
			},
		}
	case lower == "" || strings.HasPrefix(lower, "image/"):
		return model.MessageContentPart{
			Type: "image_url",
			ImageURL: &model.ImageURL{
				URL: fmt.Sprintf("data:%s;base64,%s", blob.MimeType, blob.Data),
			},
		}
	default:
		return model.MessageContentPart{
			Type: "file",
			File: &model.File{
				FileData:  fmt.Sprintf("data:%s;base64,%s", blob.MimeType, blob.Data),
				MediaType: blob.MimeType,
			},
		}
	}
}
