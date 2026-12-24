package anthropic

import "encoding/json"

// Explicit zero output is meaningful to live progress. Keep the wire shape
// and billing numbers unchanged; input-only usage remains unknown.
func (u *Usage) UnmarshalJSON(data []byte) error {
	type alias Usage
	var wire struct {
		alias
		Output *int64 `json:"output_tokens"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*u = Usage(wire.alias)
	if wire.Output != nil {
		u.OutputTokens = *wire.Output
		u.OutputZeroReported = *wire.Output == 0
	}
	return nil
}
