package relay

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestImagesSSETruncatedLargeDataEventIsNotDelivered(t *testing.T) {
	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations", "{}")
	const start = `data: {"type":"image_generation.partial_image","b64_json":"`
	upstream := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(start + strings.Repeat("A", imagesSSEFrameFlushBytes()) + "\n")),
	}
	defer upstream.Body.Close()

	_, _, err := proxySSE(c.Request.Context(), c, upstream, 0, &rawProtocolRelayMetrics{}, true)
	if err == nil {
		t.Error("truncated image event was reported as success")
	}
	if strings.Contains(rec.Body.String(), "image_generation.partial_image") {
		t.Error("unclosed image data event was delivered to the client")
	}
}

