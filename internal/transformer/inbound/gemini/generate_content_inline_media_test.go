package gemini

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	outboundgemini "github.com/zhizhishu/moxia/internal/transformer/outbound/gemini"
)

const (
	geminiTestPDFData   = "JVBERi0xLjQK"
	geminiTestWAVData   = "UklGRg=="
	geminiTestImageData = "UklGRi1XRUI="
)

// C-P0-3: an audio inlineData must keep its audio carrier — no regression from the
// classification split that sends documents to the internal "file" part.
func TestConvertGeminiInlineDataAudioStaysAudio(t *testing.T) {
	part := convertGeminiInlineData(&model.GeminiBlob{MimeType: "audio/wav", Data: geminiTestWAVData})
	if part.Type != "input_audio" || part.Audio == nil {
		t.Fatalf("audio inlineData must stay an input_audio part, got %#v", part)
	}
	if part.Audio.Format != "wav" || part.Audio.Data != geminiTestWAVData {
		t.Fatalf("unexpected audio carrier: %#v", part.Audio)
	}
	if part.ImageURL != nil || part.File != nil {
		t.Fatalf("audio inlineData must not turn into an image/file part: %#v", part)
	}
}

// C-P0-3: an image/* inlineData must keep its image carrier and its exact MIME in the
// data URL — no regression from the classification split.
func TestConvertGeminiInlineDataImageStaysImageURL(t *testing.T) {
	for _, mime := range []string{"image/png", "image/webp", "image/jpeg"} {
		t.Run(mime, func(t *testing.T) {
			part := convertGeminiInlineData(&model.GeminiBlob{MimeType: mime, Data: geminiTestImageData})
			if part.Type != "image_url" || part.ImageURL == nil {
				t.Fatalf("%s inlineData must stay an image_url part, got %#v", mime, part)
			}
			want := "data:" + mime + ";base64," + geminiTestImageData
			if part.ImageURL.URL != want {
				t.Fatalf("image url = %q, want %q", part.ImageURL.URL, want)
			}
			if part.File != nil || part.Audio != nil {
				t.Fatalf("%s inlineData must not carry a file/audio payload: %#v", mime, part)
			}
		})
	}
}

// C-P0-3 core fix: application/pdf and every other non-image/non-audio document MIME
// becomes the shared internal "file" carrier (base64 data URL + MediaType) instead of
// being delivered downstream as an image.
func TestConvertGeminiInlineDataDocumentBecomesFile(t *testing.T) {
	for _, mime := range []string{
		"application/pdf",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"text/csv",
	} {
		t.Run(mime, func(t *testing.T) {
			part := convertGeminiInlineData(&model.GeminiBlob{MimeType: mime, Data: geminiTestPDFData})
			if part.Type != "file" || part.File == nil {
				t.Fatalf("%s inlineData must become an internal file part, got %#v", mime, part)
			}
			if part.ImageURL != nil {
				t.Fatalf("%s must not be delivered as an image: %#v", mime, part.ImageURL)
			}
			if part.File.MediaType != mime {
				t.Fatalf("media type = %q, want %q (original MIME must be preserved)", part.File.MediaType, mime)
			}
			want := "data:" + mime + ";base64," + geminiTestPDFData
			if part.File.FileData != want {
				t.Fatalf("file data = %q, want %q", part.File.FileData, want)
			}
		})
	}
}

// An inlineData without a MIME type carries nothing proving it is a document, so it
// keeps the legacy image_url shape (never a guessed document type).
func TestConvertGeminiInlineDataWithoutMimeKeepsLegacyImageURL(t *testing.T) {
	part := convertGeminiInlineData(&model.GeminiBlob{Data: geminiTestImageData})
	if part.Type != "image_url" || part.ImageURL == nil {
		t.Fatalf("mime-less inlineData must keep the legacy image_url shape, got %#v", part)
	}
	want := "data:;base64," + geminiTestImageData
	if part.ImageURL.URL != want {
		t.Fatalf("image url = %q, want %q", part.ImageURL.URL, want)
	}
}

// The no-network round trip through the real inbound + outbound Gemini transformers:
// a client that attaches a PDF, an audio clip and an image must see each inlineData
// re-emitted with its ORIGINAL mimeType (and bytes) on a Gemini -> Gemini replay. This
// is the check that the outbound file treatment does not re-derive or default the MIME
// type away.
func TestGeminiInlineDataMIMERoundTripsOnGeminiToGemini(t *testing.T) {
	ctx := WithRequestOptions(context.Background(), "gemini-2.5-flash", false)
	body := []byte(`{
		"contents":[
			{"role":"user","parts":[
				{"text":"read these"},
				{"inlineData":{"mimeType":"application/pdf","data":"` + geminiTestPDFData + `"}},
				{"inlineData":{"mimeType":"audio/wav","data":"` + geminiTestWAVData + `"}},
				{"inlineData":{"mimeType":"image/webp","data":"` + geminiTestImageData + `"}}
			]}
		]
	}`)

	internal, err := (&GenerateContentInbound{}).TransformRequest(ctx, body)
	if err != nil {
		t.Fatalf("TransformRequest returned error: %v", err)
	}
	if len(internal.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d: %#v", len(internal.Messages), internal.Messages)
	}
	parts := internal.Messages[0].Content.MultipleContent
	if len(parts) != 4 {
		t.Fatalf("expected 4 internal parts (text + pdf + audio + image), got %d: %#v", len(parts), parts)
	}
	if parts[0].Type != "text" {
		t.Fatalf("expected the leading text part, got %#v", parts[0])
	}
	if parts[1].Type != "file" || parts[1].File == nil || parts[1].File.MediaType != "application/pdf" {
		t.Fatalf("expected the PDF to become an internal file part, got %#v", parts[1])
	}
	if parts[2].Type != "input_audio" || parts[2].Audio == nil {
		t.Fatalf("expected the audio inlineData to stay audio, got %#v", parts[2])
	}
	if parts[3].Type != "image_url" || parts[3].ImageURL == nil {
		t.Fatalf("expected the image inlineData to stay an image, got %#v", parts[3])
	}

	httpReq, err := (&outboundgemini.MessagesOutbound{}).TransformRequest(
		context.Background(), internal, "https://generativelanguage.googleapis.com", "test-key")
	if err != nil {
		t.Fatalf("outbound TransformRequest returned error: %v", err)
	}
	var replay model.GeminiGenerateContentRequest
	if err := json.NewDecoder(httpReq.Body).Decode(&replay); err != nil {
		t.Fatalf("decode replayed gemini request: %v", err)
	}
	if len(replay.Contents) != 1 || len(replay.Contents[0].Parts) != 4 {
		t.Fatalf("expected 1 content with 4 parts, got %#v", replay.Contents)
	}
	replayed := replay.Contents[0].Parts
	if replayed[0].Text != "read these" {
		t.Fatalf("expected the text part to be replayed first, got %#v", replayed[0])
	}
	want := []struct {
		mime string
		data string
	}{
		{"application/pdf", geminiTestPDFData},
		{"audio/wav", geminiTestWAVData},
		{"image/webp", geminiTestImageData},
	}
	for index, expected := range want {
		part := replayed[index+1]
		if part.InlineData == nil {
			t.Fatalf("part %d (%s) did not replay as inlineData: %#v", index+1, expected.mime, part)
		}
		if part.InlineData.MimeType != expected.mime {
			t.Fatalf("part %d mimeType = %q, want the original %q", index+1, part.InlineData.MimeType, expected.mime)
		}
		if part.InlineData.Data != expected.data {
			t.Fatalf("part %d data = %q, want %q", index+1, part.InlineData.Data, expected.data)
		}
	}
}

// A document MIME that carries parameters must survive the Gemini -> Gemini round trip
// verbatim. The data-URL header cannot: xurl.ParseDataURL splits it on ";", so
// "text/plain;charset=utf-8" parses as "text/plain". The outbound file carrier therefore
// prefers File.MediaType (the original type) over the parsed data-URL type.
func TestGeminiInlineDataParameterizedMIMERoundTripsOnGeminiToGemini(t *testing.T) {
	cases := []struct {
		mime string
		data string
	}{
		{"text/plain;charset=utf-8", "aGVsbG8="},
		{"application/pdf;charset=binary", geminiTestPDFData},
	}
	for _, testCase := range cases {
		t.Run(testCase.mime, func(t *testing.T) {
			ctx := WithRequestOptions(context.Background(), "gemini-2.5-flash", false)
			body := []byte(`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"` +
				testCase.mime + `","data":"` + testCase.data + `"}}]}]}`)

			internal, err := (&GenerateContentInbound{}).TransformRequest(ctx, body)
			if err != nil {
				t.Fatalf("TransformRequest returned error: %v", err)
			}
			parts := internal.Messages[0].Content.MultipleContent
			if len(parts) != 1 || parts[0].Type != "file" || parts[0].File == nil {
				t.Fatalf("expected one internal file part, got %#v", parts)
			}
			if parts[0].File.MediaType != testCase.mime {
				t.Fatalf("media type = %q, want the original %q", parts[0].File.MediaType, testCase.mime)
			}

			httpReq, err := (&outboundgemini.MessagesOutbound{}).TransformRequest(
				context.Background(), internal, "https://generativelanguage.googleapis.com", "test-key")
			if err != nil {
				t.Fatalf("outbound TransformRequest returned error: %v", err)
			}
			var replay model.GeminiGenerateContentRequest
			if err := json.NewDecoder(httpReq.Body).Decode(&replay); err != nil {
				t.Fatalf("decode replayed gemini request: %v", err)
			}
			if len(replay.Contents) != 1 || len(replay.Contents[0].Parts) != 1 {
				t.Fatalf("expected 1 content with 1 part, got %#v", replay.Contents)
			}
			blob := replay.Contents[0].Parts[0].InlineData
			if blob == nil {
				t.Fatalf("expected inlineData on replay, got %#v", replay.Contents[0].Parts[0])
			}
			if blob.MimeType != testCase.mime {
				t.Fatalf("replayed mimeType = %q, want the original %q", blob.MimeType, testCase.mime)
			}
			if blob.Data != testCase.data {
				t.Fatalf("replayed data = %q, want %q", blob.Data, testCase.data)
			}
		})
	}
}
