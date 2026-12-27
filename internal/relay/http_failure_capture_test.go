package relay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestNormalHTTPFailureDocument(t *testing.T) {
	d := &debugRecorder{start: time.Now(), failuresOnly: true, scopedSecrets: []string{"opaque-inbound-fixture"}}
	safe := strings.Repeat("a", 9000)
	doc := "{\n  \"detail\": \"" + safe + "\", \"d\": 1e+3, \"d\": 2\n}"
	for i := 0; i < 38; i++ {
		c := d.begin(9, "channel", 7, []string{"opaque-outbound-fixture"}, nil)
		c.end(nil, &http.Response{StatusCode: 401}, nil)
		body := `{"client_secret":"opaque-unknown-fixture","reason":"opaque-outbound-fixture opaque-inbound-fixture diagnostic"}`
		if i == 0 {
			body = doc
		}
		c.errorBody([]byte(body))
	}
	info := d.build(0, time.Time{})
	if info == nil || len(info.Calls) != 38 || info.DroppedCalls != 0 || info.Calls[0].ErrorBody != doc {
		t.Fatal("did not preserve complete documents/statuses for 38 separate sends")
	}
	// Admin-only debug_info keeps the raw upstream error body verbatim.
	raw, _ := json.Marshal(info)
	for _, want := range []string{"opaque-outbound-fixture", "opaque-inbound-fixture", "opaque-unknown-fixture"} {
		if !strings.Contains(string(raw), want) {
			t.Fatal("admin debug_info must keep the raw upstream error body unredacted")
		}
	}
	if info.Calls[1].ErrorBody != `{"client_secret":"opaque-unknown-fixture","reason":"opaque-outbound-fixture opaque-inbound-fixture diagnostic"}` {
		t.Fatalf("raw error body changed: %q", info.Calls[1].ErrorBody)
	}
	for _, c := range info.Calls {
		if c.Status != 401 || c.ErrorBodyState != "complete" || len(c.RequestHeaders)+len(c.ResponseHeaders) > 0 {
			t.Fatal("not a failure-only capture")
		}
	}
	row := dbmodel.RelayLog{DebugInfo: info}
	if op.RelayLogRedact(row).DebugInfo != nil || op.RelayLogOmitContent(row).DebugInfo != nil {
		t.Fatal("private document escaped the detail boundary")
	}
}

func TestHTTPFailureBodyRefusesIncompleteDocuments(t *testing.T) {
	for _, tc := range []struct {
		name, text, state string
		err               error
	}{
		{"reader", "provider partial", "read_error", errors.New("fixture read failed")},
		{"empty", "", "complete", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &debugRecorder{start: time.Now(), failuresOnly: true}
			c := d.begin(1, "", 1, nil, nil)
			c.end(nil, &http.Response{StatusCode: 502}, nil)
			c.errorBody([]byte(tc.text), tc.err)
			info := d.build(0, time.Time{})
			if len(info.Calls) != 1 || info.Calls[0].Status != 502 || info.Calls[0].ErrorBodyState != tc.state || info.Calls[0].ErrorBody != "" {
				t.Fatal("partial body, missing status, or wrong capture state")
			}
		})
	}
}

func TestHTTPFailureBodyKnownCompleteAtLimit(t *testing.T) {
	d := &debugRecorder{start: time.Now(), failuresOnly: true}
	c := d.begin(1, "", 1, nil, nil)
	c.end(nil, &http.Response{StatusCode: 502, Header: http.Header{"Content-Length": {"16384"}}}, nil)
	text := strings.Repeat("a", upstreamErrorBodyLimit)
	c.errorBody([]byte(text))
	if c.rec.ErrorBodyState != "complete" || c.rec.ErrorBody != text {
		t.Fatal("known-length body was not preserved as complete")
	}
}

func TestHTTPFailureBodyPreservesReceivedText(t *testing.T) {
	for name, text := range map[string]string{
		"malformed_json": "{",
		"plain_text":     "upstream said: token=opaque-plain-fixture",
		"at_old_limit":   strings.Repeat("a", upstreamErrorBodyLimit),
		"large_adapter":  strings.Repeat("z", 1<<20) + "end-of-document",
		"utf8_boundary":  strings.Repeat("a", upstreamErrorBodyLimit-1) + "中文",
	} {
		t.Run(name, func(t *testing.T) {
			d := &debugRecorder{start: time.Now(), failuresOnly: true}
			c := d.begin(1, "", 1, []string{"opaque-plain-fixture"}, nil)
			c.end(nil, &http.Response{StatusCode: 502}, nil)
			c.errorBody([]byte(text))
			info := d.build(0, time.Time{})
			if info == nil || info.Truncated || len(info.Calls) != 1 || info.Calls[0].ErrorBodyState != "complete" || info.Calls[0].ErrorBody != text {
				t.Fatal("administrator error document was lost or rewritten")
			}
		})
	}
}

func TestHTTPFailureBodyOverflowIsExplicit(t *testing.T) {
	d := &debugRecorder{start: time.Now(), failuresOnly: true}
	for _, n := range []int{maxFailureDocumentBytes + 1, maxFailureDocumentBytes, 1} {
		c := d.begin(1, "", 1, nil, nil)
		c.end(nil, &http.Response{StatusCode: 502}, nil)
		c.errorBody([]byte(strings.Repeat("a", n)))
	}
	info := d.build(0, time.Time{})
	if info == nil || !info.Truncated || len(info.Calls) != 3 || info.Calls[0].ErrorBodyState != "size_limit" ||
		len(info.Calls[1].ErrorBody) != maxFailureDocumentBytes || info.Calls[1].ErrorBodyState != "complete" ||
		info.Calls[2].ErrorBodyState != "row_limit" {
		t.Fatal("overflow must remain visible without dropping an already accepted error body")
	}
}
