package relay

import (
	"fmt"
	"go/format"
	"os"
	"strings"
	"testing"
)

func TestFmtProbeChangedGoFiles(t *testing.T) {
	files := []string{
		"internal/client/http.go",
		"internal/client/utls_transport.go",
		"internal/client/request_header_order.go",
		"internal/relay/outbound_request.go",
		"internal/relay/outbound_shaping.go",
		"internal/relay/prompt_override.go",
		"internal/relay/raw_protocol_attempt.go",
		"internal/relay/relay_fallback.go",
		"internal/relay/relay_response_observation.go",
		"internal/relay/relay_send.go",
		"internal/relay/responses_native_projection.go",
		"internal/relay/responses_native_stream.go",
		"internal/relay/never_responses_passthrough.go",
		"internal/relay/never_responses_passthrough_test.go",
		"internal/server/router/router.go",
		"internal/server/middleware/raw_headers.go",
		"internal/requestctx/raw_headers.go",
		"internal/transformer/inbound/openai/response_result.go",
		"internal/transformer/inbound/openai/response_types.go",
		"internal/transformer/model/model.go",
	}
	var all []string
	for _, name := range files {
		raw, err := os.ReadFile("../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		formatted, err := format.Source(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(raw) == string(formatted) {
			continue
		}
		oldLines := strings.Split(string(raw), "\n")
		newLines := strings.Split(string(formatted), "\n")
		for i := 0; i < len(oldLines) || i < len(newLines); i++ {
			var a, b string
			if i < len(oldLines) {
				a = oldLines[i]
			}
			if i < len(newLines) {
				b = newLines[i]
			}
			if a != b {
				all = append(all, fmt.Sprintf("%s line %d:\nold=%q\nnew=%q", name, i+1, a, b))
				break
			}
		}
	}
	if len(all) > 0 {
		t.Fatalf("FMT_DIFFS\n%s", strings.Join(all, "\n"))
	}
}
