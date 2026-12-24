package relay

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/requestsource"
)

func TestTransportCredentialProjectionAtWarningAndImageLog(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const key = "opaque#tail&trace=syntheticprivate"
	query := url.Values{"key": {key}, "alt": {"sse"}, "access_token": {"other-private-fixture#opaque-tail"}}
	wire := "https://upstream.invalid/v1/model:generateContent?" + query.Encode()
	cause := errors.New("synthetic connection refused")
	transport := &url.Error{Op: "Post", URL: wire, Err: cause}
	err := fmt.Errorf("channel failed: %w", transport)
	ch := &model.Channel{}
	ra := &relayAttempt{channel: ch, usedKey: model.ChannelKey{ChannelKey: key}}
	var warning string
	ra.warnTransportFailure(func(format string, args ...any) {
		warning = fmt.Sprintf(format, args...)
	}, "failed to send request", err)

	// The source and submitted prompt are deliberately sensitive-looking. Only
	// the observer's upstream diagnostic changes, never the input or error chain.
	m := newImagesRelayMetrics(0, 0, "", "fixture", "images_generations", "/v1/images/generations")
	m.targetUpstream(ch, 1, key)
	m.RequestContent = "user explicitly wrote: " + key
	slot := requestsource.NewMCPLogSlot()
	m.saveLog(ctx, slot, err, time.Millisecond, nil, 0, "")
	row := slot.Finalize()
	if row == nil || row.RequestContent != m.RequestContent {
		t.Fatal("lost or rewrote inbound evidence")
	}
	for _, text := range []string{row.Error, warning, loggedFailureMessage(errors.New(geminiURLKeyError().Error()), nil)} {
		for _, secret := range []string{key, url.QueryEscape(key), "syntheticprivate", "other-private-fixture", "opaque-tail", fakeGeminiKey} {
			if strings.Contains(text, secret) {
				t.Fatalf("diagnostic kept synthetic credential: %s", text)
			}
		}
		if !strings.Contains(text, "connection refused") || !strings.Contains(text, "alt=sse") || !strings.Contains(text, "generateContent") && !strings.Contains(text, "GenerateContent") {
			t.Fatalf("lost the safe diagnostic: %s", text)
		}
	}
	var original *url.Error
	if !errors.Is(err, cause) || !errors.As(err, &original) || original != transport || original.URL != wire {
		t.Fatal("the transport error or original URL changed")
	}
}

func TestRawDispatchAuthorizesEffectiveModel(t *testing.T) {
	const wire, implicit = "mapped-model", "endpoint-default"
	for _, tc := range []struct {
		name                        string
		multi, field, omit, present bool
		want                        string
	}{
		{"multipart-implicit", true, false, true, false, implicit},
		{"multipart-explicit", true, true, true, false, wire},
		{"json-implicit", false, false, true, false, implicit},
		{"json-explicit", false, false, true, true, wire},
		{"json-injected", false, false, false, false, wire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := RawProtocolOptions{DefaultModel: implicit, OmitAbsentModel: tc.omit, hasMultipartModel: tc.field}
			var payload map[string]any
			if tc.present {
				payload = map[string]any{"model": "alias"}
			}
			if got := o.dispatchModel(wire, tc.multi, payload); got != tc.want {
				t.Fatalf("authorized %q instead of %q", got, tc.want)
			}
		})
	}
}
