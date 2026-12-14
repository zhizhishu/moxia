package decisionbase

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecodeValid(t *testing.T) {
	empty, err := Decode("")
	if err != nil || empty.Configured() || empty.EffectiveTimeout() != 2*time.Second {
		t.Fatalf("empty decode = %+v, err=%v", empty, err)
	}

	cfg, err := Decode(`{"channel_id":93,"model":" gpt-6-luna ","timeout_seconds":5}`)
	if err != nil {
		t.Fatalf("valid decode failed: %v", err)
	}
	if !cfg.Configured() || cfg.ChannelID != 93 || cfg.Model != "gpt-6-luna" || cfg.EffectiveTimeout() != 5*time.Second {
		t.Fatalf("unexpected decoded config: %+v", cfg)
	}

	zeroTimeout, err := Decode(`{"channel_id":93,"model":"gpt-6-luna"}`)
	if err != nil || zeroTimeout.EffectiveTimeout() != 2*time.Second {
		t.Fatalf("zero timeout decode = %+v, err=%v", zeroTimeout, err)
	}
}

func TestDecodeInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"unknown field", `{"channel_id":93,"model":"gpt-6-luna","extra":1}`},
		{"trailing garbage", `{"channel_id":93,"model":"gpt-6-luna"} {}`},
		{"negative channel", `{"channel_id":-1,"model":""}`},
		{"half channel only", `{"channel_id":93,"model":""}`},
		{"half model only", `{"channel_id":0,"model":"gpt-6-luna"}`},
		{"timeout too small", `{"channel_id":93,"model":"gpt-6-luna","timeout_seconds":-1}`},
		{"timeout too large", `{"channel_id":93,"model":"gpt-6-luna","timeout_seconds":61}`},
		{"model too long", `{"channel_id":93,"model":"` + strings.Repeat("a", 256) + `"}`},
		{"model control char", `{"channel_id":93,"model":"gpt\n6"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.raw)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
		})
	}
}
