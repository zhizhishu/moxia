package openai

import (
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// A Responses upstream can echo back a value that already carries moxia's internal
// provider tag (moxia's own client-facing Responses writer emits those tags
// verbatim, so a replayed history legitimately contains one). The writeback must
// keep it intact instead of tagging it a second time — a double tag buries the
// inner one and makes the blob undecodable for every consumer.
func TestConvertToLLMResponseFromResponsesKeepsExistingSignatureTag(t *testing.T) {
	ciphertext := "gAAAAABencrypted-already-tagged"
	alreadyTagged := model.TagOpenAIEncryptedContent(ciphertext)

	got := convertToLLMResponseFromResponses(&ResponsesResponse{
		ID:    "resp_tagged",
		Model: "gpt-5.5",
		Output: []ResponsesItem{{
			Type:             "reasoning",
			Summary:          []ResponsesReasoningSummary{{Type: "summary_text", Text: "thought"}},
			EncryptedContent: &alreadyTagged,
		}},
	})
	if got == nil || len(got.Choices) != 1 || got.Choices[0].Message == nil {
		t.Fatalf("expected one assistant choice, got %#v", got)
	}
	signature := got.Choices[0].Message.ReasoningSignature
	if signature == nil {
		t.Fatal("encrypted_content was dropped")
	}
	if *signature != alreadyTagged {
		t.Fatalf("signature = %q, want the incoming tagged value %q", *signature, alreadyTagged)
	}
	if strings.Count(*signature, "\x00rs-openai-enc:") != 1 {
		t.Fatalf("signature was tagged twice: %q", *signature)
	}
	if raw, ok := model.OpenAIEncryptedContent(signature); !ok || raw != ciphertext {
		t.Fatalf("signature decodes to %q (ok=%v), want the raw ciphertext %q", raw, ok, ciphertext)
	}
}

// An untagged blob keeps the pre-existing behaviour: it becomes OpenAI-tagged, so a
// cross-protocol replay can never emit it as another provider's signature.
func TestConvertToLLMResponseFromResponsesTagsUntaggedSignature(t *testing.T) {
	ciphertext := "gAAAAABencrypted-untagged"

	got := convertToLLMResponseFromResponses(&ResponsesResponse{
		ID:    "resp_untagged",
		Model: "gpt-5.5",
		Output: []ResponsesItem{{
			Type:             "reasoning",
			EncryptedContent: &ciphertext,
		}},
	})
	if got == nil || len(got.Choices) != 1 || got.Choices[0].Message == nil {
		t.Fatalf("expected one assistant choice, got %#v", got)
	}
	signature := got.Choices[0].Message.ReasoningSignature
	raw, ok := model.OpenAIEncryptedContent(signature)
	if !ok || raw != ciphertext {
		t.Fatalf("signature = %#v, want OpenAI-tagged %q", signature, ciphertext)
	}
}
