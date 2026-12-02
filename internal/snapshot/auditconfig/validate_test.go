package auditconfig

import (
	"errors"
	"testing"
)

func TestSaveContractWithoutRuntimeRegistration(t *testing.T) {
	for _, raw := range []string{"", "null", "{}", `{"rules":[{"id":"x","literals":["word"]}]}`,
		`{"enabled":true,"channel_id":1,"model":" decisions "}`,
		`{"enabled":true,"openai":{"channel_id":2,"model":"moderation"}}`} {
		if err := Validate(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"enabled":true}`, `{"scope":"invalid"}`, `{"rules":[{"id":"x","literals":[" "]}]}`,
		`{"enabled":true,"rules":[{"id":"x","literals":["word"]}]}`, `{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":2}}}`} {
		if err := Validate(raw); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: want invalid config, got %v", raw, err)
		}
	}
}
