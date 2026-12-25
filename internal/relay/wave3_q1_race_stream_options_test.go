package relay

import (
	"testing"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestWave3Q1CloneInternalRequestIsolatesStreamOptions(t *testing.T) {
	stream := true
	parent := &transformerModel.InternalLLMRequest{
		Model:         "gpt-5.6-sol",
		Stream:        &stream,
		StreamOptions: &transformerModel.StreamOptions{IncludeUsage: false},
	}
	candidateA := cloneInternalRequestForRetry(parent)
	candidateB := cloneInternalRequestForRetry(parent)
	if candidateA.StreamOptions == nil || candidateB.StreamOptions == nil {
		t.Fatalf("stream options lost: a=%#v b=%#v", candidateA.StreamOptions, candidateB.StreamOptions)
	}
	if candidateA.StreamOptions == parent.StreamOptions ||
		candidateB.StreamOptions == parent.StreamOptions ||
		candidateA.StreamOptions == candidateB.StreamOptions {
		t.Fatalf("race candidates share writable StreamOptions pointers: parent=%p a=%p b=%p",
			parent.StreamOptions, candidateA.StreamOptions, candidateB.StreamOptions)
	}
	candidateA.StreamOptions.IncludeUsage = true
	if parent.StreamOptions.IncludeUsage || candidateB.StreamOptions.IncludeUsage {
		t.Fatalf("mutating candidate A leaked: parent=%v b=%v",
			parent.StreamOptions.IncludeUsage, candidateB.StreamOptions.IncludeUsage)
	}
}
