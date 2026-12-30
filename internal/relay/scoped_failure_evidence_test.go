package relay

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func TestScopedDebugFailureDocumentParity(t *testing.T) {
	setupRelayErrorDB(t)
	setLogModeForTest(t, dbmodel.LogModeNormal)
	const id = 81723
	const address = "https://provider.invalid/compat%2Fv1"
	const marker = "fixture-private-diagnostic"
	// Reading the tail into the judge instead of just the evidence would turn
	// this retryable 503 into a policy denial. Whitespace and duplicate keys matter.
	document := " \r\n{\"trace\":\"" + marker + "\",\"d\":1e+3,\"d\":2,\"padding\":\"" + strings.Repeat("a", upstreamErrorBodyLimit) +
		`", "error":{"code":"content_policy_violation","message":"` + marker + ` <tag> 中文"}}` + "\n"
	if !newUpstreamError(503, []byte(document)).policyDenial {
		t.Fatal("fixture must distinguish a full-document classification from the prefix")
	}
	var wire bytes.Buffer
	zw := gzip.NewWriter(&wire)
	if _, err := io.WriteString(zw, document); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	want := newUpstreamError(503, []byte(document[:upstreamErrorBodyLimit]))
	wantStatus, wantType, wantCode, wantMsg := relayErrorResponseFor(want, clientErrorScope{})
	observe := func(scoped bool) {
		t.Helper()
		inbound := http.Header{"Authorization": {"Bearer fixture-inbound"}, "Anthropic-Version": {"2023-06-01"}}
		d := newDebugRecorderForAPIKey(id, time.Now(), inbound)
		if d == nil || d.scoped != scoped || d.failuresOnly == scoped {
			t.Fatalf("wrong recorder for scoped=%v", scoped)
		}
		d.target(&dbmodel.Channel{ID: 9, Name: "private-channel", BaseUrls: []dbmodel.BaseUrl{{URL: address}}}, 2, "fixture-outbound")
		c := d.beginTarget()
		req, err := http.NewRequest(http.MethodPost, address+"/chat/completions?key=fixture-outbound", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer fixture-outbound")
		resp := &http.Response{StatusCode: 503, Body: io.NopCloser(bytes.NewReader(wire.Bytes())), Header: http.Header{
			"Set-Cookie": {"sid=fixture-issued; HttpOnly"}, "Content-Encoding": {"gzip"},
		}}
		c.end(req, resp, nil)
		classified, err := c.readErrorResponse(resp)
		if err != nil || string(classified) != want.Body() || resp.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("scoped=%v: changed classification prefix, error or live encoding: %v", scoped, err)
		}
		got := newUpstreamError(resp.StatusCode, classified)
		status, typ, code, msg := relayErrorResponseFor(got, clientErrorScope{})
		if !reflect.DeepEqual(got, want) || status != wantStatus || typ != wantType || code != wantCode || msg != wantMsg || strings.Contains(msg, marker) {
			t.Fatalf("scoped=%v: evidence changed retry classification or downstream projection", scoped)
		}
		row := dbmodel.RelayLog{DebugInfo: d.build(time.Second, time.Time{})}
		op.ProjectOperatorLogContent(&row)
		info := row.DebugInfo
		if info == nil || info.Truncated || len(info.Calls) != 1 {
			t.Fatalf("scoped=%v: missing or truncated record", scoped)
		}
		call := info.Calls[0]
		if call.ErrorBody != document || call.ErrorBodyState != "complete" || call.Status != 503 || call.ChannelKeyID != 2 {
			t.Fatalf("scoped=%v: changed the administrator document or its attribution", scoped)
		}
		if scoped {
			if call.URL != address+"/chat/completions" || len(info.InboundHeaders) != 1 || len(call.ResponseHeaders) == 0 || len(call.RequestHeaders) == 0 {
				t.Fatal("scoped mode did not add safe protocol evidence")
			}
		} else if call.URL != "" || len(info.InboundHeaders)+len(call.RequestHeaders)+len(call.ResponseHeaders) != 0 {
			t.Fatal("ordinary mode retained protocol metadata")
		}
		raw, err := json.Marshal(info)
		if err != nil || bytes.Contains(raw, []byte("fixture-inbound")) || bytes.Contains(raw, []byte("fixture-outbound")) || bytes.Contains(raw, []byte("fixture-issued")) {
			t.Fatal("an authentication header escaped the protocol projection")
		}
		if op.RelayLogRedact(row).DebugInfo != nil || op.RelayLogOmitContent(row).DebugInfo != nil {
			t.Fatal("private document reached user, list or stream projection")
		}
	}
	observe(false)
	disable, err := enableScopedDebugCapture(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(disable)
	observe(true)
	disable()
	observe(false)
}

func TestScopedDebugFailureStatesMatchOrdinary(t *testing.T) {
	readErr := errors.New("fixture interrupted")
	prefix := strings.Repeat("p", upstreamErrorBodyLimit)
	for _, tc := range []struct {
		name, state, text, retained, encoding string
		readErr                               error
		used                                  int
	}{
		{name: "empty", state: "complete"},
		{name: "missing", state: "not_read"},
		{name: "short_read", state: "read_error", text: "broken", readErr: readErr},
		{name: "tail_failure", state: "incomplete", text: prefix + "part", retained: prefix + "part", readErr: readErr},
		{name: "split_tail_rune", state: "incomplete", text: prefix + "\xe4\xb8", retained: prefix, readErr: readErr},
		{name: "encoding", state: "unsupported_encoding", text: "opaque", encoding: "unknown"},
		{name: "binary", state: "non_text", text: "a\x00b"},
		{name: "row_boundary", state: "row_limit", used: maxFailureDocumentBytes - 3, text: "ab中文", retained: "ab"},
		{name: "split_probe_rune", state: "row_limit", used: maxFailureDocumentBytes - upstreamErrorBodyLimit - 1, text: prefix + "中文", retained: prefix},
		{name: "row_full", state: "row_limit", used: maxFailureDocumentBytes, text: "unavailable"},
		{name: "document_limit", state: "size_limit", text: strings.Repeat("x", maxFailureDocumentBytes) + "!"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, d := range []*debugRecorder{{start: time.Now(), failuresOnly: true}, newScopedDebugRecorder(time.Now(), nil)} {
				d.bodyBytes = tc.used
				c := d.begin(10, "", 1, nil, nil)
				resp := &http.Response{StatusCode: 502, Header: http.Header{"Content-Encoding": {tc.encoding}}}
				var reader io.Reader = strings.NewReader(tc.text)
				if tc.readErr != nil {
					reader = io.MultiReader(reader, iotest.ErrReader(tc.readErr))
				}
				if tc.state != "not_read" {
					resp.Body = io.NopCloser(reader)
				}
				c.end(nil, resp, nil)
				if c.rec.ErrorBodyState != "not_read" {
					t.Fatal("failure without a read must not be presented as empty")
				}
				retained := tc.retained
				if tc.state == "size_limit" {
					// Adapter already read the probe byte; avoid timing an 8 MiB read.
					c.errorBody([]byte(tc.text))
					retained = tc.text[:maxFailureDocumentBytes]
				} else {
					b, err := c.readErrorResponse(resp)
					wantErr := tc.readErr
					if len(tc.text) >= upstreamErrorBodyLimit {
						wantErr = nil
					}
					if err != wantErr || string(b) != tc.text[:min(len(tc.text), upstreamErrorBodyLimit)] {
						t.Fatalf("scoped=%v: wrong relay bytes/error: len=%d err=%v", d.scoped, len(b), err)
					}
				}
				info := d.build(time.Second, time.Time{})
				if info == nil || len(info.Calls) != 1 || info.Truncated != (tc.state != "complete") ||
					info.Calls[0].ErrorBodyState != tc.state || info.Calls[0].ErrorBody != retained || d.bodyBytes != tc.used+len(retained) {
					t.Fatalf("scoped=%v: wrong document/state/budget for %s", d.scoped, tc.state)
				}
			}
		})
	}
}

func TestScopedDebugFailureSlotsSurviveProtocolLimit(t *testing.T) {
	d := newScopedDebugRecorder(time.Now(), nil)
	const rich = dbmodel.RelayLogDebugMaxCalls
	// Finish one rich call last, as in a race. Successful calls must not
	// consume any failure slots, even though they appear in the same row.
	late := d.begin(1, "", 1, nil, nil)
	for i := 1; i < rich; i++ {
		c := d.begin(1, "", 1, nil, nil)
		c.end(nil, &http.Response{StatusCode: 200}, nil)
	}
	for i := 0; i < maxHTTPFailureCalls; i++ {
		c := d.begin(2, "", i+1, nil, nil)
		c.end(nil, &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}}}, nil)
		c.errorBody([]byte("retry later"))
	}
	late.end(nil, &http.Response{StatusCode: 500}, nil)
	late.errorBody([]byte("over budget"))
	info := d.build(0, time.Time{})
	if info == nil || len(info.Calls) != rich-1+maxHTTPFailureCalls || info.DroppedCalls != 1 || !info.Truncated || d.bodyBytes != maxHTTPFailureCalls*len("retry later") {
		t.Fatal("protocol calls took failure slots or a dropped call consumed document budget")
	}
	for i, call := range info.Calls {
		if i < rich-1 {
			if call.Status != 200 || call.ErrorBodyState != "" || call.ErrorBody != "" {
				t.Fatal("invented a failure on a successful send")
			}
		} else if call.Status != 429 || call.ErrorBody != "retry later" || call.ErrorBodyState != "complete" || len(call.ResponseHeaders) != 0 {
			t.Fatal("failure after protocol limit was lost or captured rich metadata")
		}
	}
}

func TestDebugRequestURLKeepsProtocolPath(t *testing.T) {
	const path = "https://provider.invalid/compat%2Fv1/models:generateContent"
	const raw = "https://user:fixture-password@provider.invalid/compat%2Fv1/models:generateContent?alt=sse&key=fixture%26key&api-version=2026-01#private"
	req, err := http.NewRequest(http.MethodPost, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []*debugRecorder{{start: time.Now()}, newScopedDebugRecorder(time.Now(), nil)} {
		d.target(&dbmodel.Channel{BaseUrls: []dbmodel.BaseUrl{{URL: "https://provider.invalid/compat%2Fv1"}}}, 3, "fixture&key")
		c := d.beginTarget()
		c.end(req, &http.Response{StatusCode: 200}, nil)
		want := path
		if !d.scoped {
			want += "?alt=sse&key=***&api-version=2026-01"
		}
		if c.rec.URL != want || req.URL.String() != raw {
			t.Fatalf("scoped=%v: rewrote a public URL/path or modified the request", d.scoped)
		}
	}
	encoded, err := http.NewRequest(http.MethodPost, "https://provider.invalid/v1/fixture%2Fpath?alt=sse&echo=fixture%26query", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := debugRequestURL(encoded.URL, []string{"fixture/path", "fixture&query"}, false)
	if strings.Contains(got, "fixture") || !strings.HasPrefix(got, "https://provider.invalid/v1/") || !strings.Contains(got, "?alt=sse") {
		t.Fatal("URL evidence lost a public field or leaked an encoded credential")
	}
}
