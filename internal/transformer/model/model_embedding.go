package model

import (
	"encoding/json"
	"errors"
)

// EmbeddingInput represents the input for embedding requests.
// It can be a single string or an array of strings.
type EmbeddingInput struct {
	Single   *string
	Multiple []string
	// Raw preserves input shapes beyond the two string forms — the OpenAI spec also
	// allows pre-tokenized input (an int array, or an array of int arrays), which
	// tiktoken-based RAG stacks do send. Rejecting them here used to surface as an
	// HTTP 500 to the client; reference gateways (new-api) simply pass unrecognized
	// input through and let the upstream judge. Kept as the original bytes so the
	// outbound rebuild is byte-faithful.
	Raw json.RawMessage
}

func (i EmbeddingInput) MarshalJSON() ([]byte, error) {
	if i.Single != nil {
		return json.Marshal(i.Single)
	}

	if len(i.Multiple) > 0 {
		return json.Marshal(i.Multiple)
	}

	if len(i.Raw) > 0 {
		return i.Raw, nil
	}

	return []byte("null"), nil
}

func (i *EmbeddingInput) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		i.Single = &str
		return nil
	}

	var strs []string

	err = json.Unmarshal(data, &strs)
	if err == nil {
		i.Multiple = strs
		return nil
	}

	// Token arrays ([1,2,3] / [[1,2],[3,4]]) and any future shape: keep the raw
	// bytes and forward verbatim; the upstream is the authority on validity.
	i.Raw = append(json.RawMessage(nil), data...)
	return nil
}

// EmbeddingObject represents a single embedding object in the response.
type EmbeddingObject struct {
	// The object type, always "embedding".
	Object string `json:"object"`
	// The index of this embedding in the list.
	Index int `json:"index"`
	// The embedding vector.
	Embedding Embedding `json:"embedding"`
}

// Embedding represents an embedding vector.
// It can be a float array or a base64-encoded string.
type Embedding struct {
	FloatArray   []float64
	Base64String *string
}

func (e Embedding) MarshalJSON() ([]byte, error) {
	if e.Base64String != nil {
		return json.Marshal(e.Base64String)
	}

	if len(e.FloatArray) > 0 {
		return json.Marshal(e.FloatArray)
	}

	return []byte("[]"), nil
}

func (e *Embedding) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		e.Base64String = &str
		return nil
	}

	var floats []float64

	err = json.Unmarshal(data, &floats)
	if err == nil {
		e.FloatArray = floats
		return nil
	}

	return errors.New("invalid embedding type")
}
