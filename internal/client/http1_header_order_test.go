package client

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"reflect"
	"strings"
	"testing"
	"time"
)

// claudeHTTP1WireHeaderOrderWant is the 21-item wire block a genuine claude-cli
// emits on its plaintext HTTP/1.1 leg (captured 2026-10-10). Positions 18-21 come
// from the CLI's own HTTP stack: only `Connection` is ADDED by us, the other three
// already exist in Go's serialisation and are moved. Written out as a literal on
// purpose — this is the byte-exact contract, so deriving it from
// claudeHTTP1WireHeaderOrder would let any typo in the table agree with itself.
var claudeHTTP1WireHeaderOrderWant = []string{
	"Accept", "Authorization", "Content-Type", "User-Agent",
	"X-Claude-Code-Session-Id", "X-Stainless-Arch", "X-Stainless-Lang",
	"X-Stainless-OS", "X-Stainless-Package-Version", "X-Stainless-Retry-Count",
	"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout",
	"anthropic-beta", "anthropic-dangerous-direct-browser-access",
	"anthropic-version", "x-app", "Connection", "Host", "Accept-Encoding",
	"Content-Length",
}

// codexExcludeFilters are the two exclusive-field filters that lead the captured
// codex block at positions 1-2, ahead of x-codex-beta-features.
var codexExcludeFilters = []string{"x-codex-exclude-stream-fields", "x-codex-exclude"}

// codexHTTP1WireHeaderOrderLegacyWant is the pre-upgrade 14-item all-lowercase
// wire block a genuine Codex CLI (reqwest/hyper) emits on its plaintext HTTP/1.1
// leg to /v1/responses (captured 2026-10-13). Literal on purpose, same reason as
// the claude table.
var codexHTTP1WireHeaderOrderLegacyWant = []string{
	"x-codex-beta-features", "x-codex-window-id", "x-codex-turn-metadata",
	"x-openai-internal-codex-responses-lite", "x-client-request-id", "session-id",
	"thread-id", "accept", "content-type", "authorization", "originator",
	"user-agent", "host", "content-length",
}

// codexHTTP1WireHeaderOrderWant is the captured 16-item block: the two filters
// prefixed to the independent legacy literal, so this oracle never derives from
// the production table.
var codexHTTP1WireHeaderOrderWant = append(append([]string{}, codexExcludeFilters...), codexHTTP1WireHeaderOrderLegacyWant...)

const (
	testClaudeBody      = `{"model":"claude-opus-5-5","messages":[]}`
	testClaudeCLIUA     = "claude-cli/2.1.198 (external, cli)"
	testClaudeSessionID = "6f1c0f4e-8b5a-4a2f-9b0f-2f6a1c9d7e33"
)

// testClaudeHeaderValues is keyed by the WIRE spelling in the want table;
// Header.Set canonicalises what it stores, so the rewriter must restore the casing.
var testClaudeHeaderValues = map[string]string{
	"Accept": "application/json", "Authorization": "Bearer test-key",
	"Content-Type": "application/json", "User-Agent": testClaudeCLIUA,
	"X-Claude-Code-Session-Id": testClaudeSessionID, "X-Stainless-Arch": "x64",
	"X-Stainless-Lang": "js", "X-Stainless-OS": "Windows",
	"X-Stainless-Package-Version": "0.70.0", "X-Stainless-Retry-Count": "0",
	"X-Stainless-Runtime": "node", "X-Stainless-Runtime-Version": "v22.14.0",
	"X-Stainless-Timeout": "600", "anthropic-beta": "oauth-2025-04-20",
	"anthropic-dangerous-direct-browser-access": "true",
	"anthropic-version":                         "2023-06-01", "x-app": "cli",
	"Accept-Encoding": "gzip, deflate, br, zstd",
}

// claudeWireRequest builds the outbound request: CANONICAL spelling, REVERSE wire
// order, so a pass proves the reordering and casing rewrite, not map insertion
// order. `Connection` is never set — the rewriter synthesizes it on the wire.
func claudeWireRequest(url string) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(testClaudeBody))
	if err != nil {
		return nil, err
	}
	for i := len(claudeHTTP1WireHeaderOrderWant) - 1; i >= 0; i-- {
		if value, ok := testClaudeHeaderValues[claudeHTTP1WireHeaderOrderWant[i]]; ok {
			req.Header.Set(claudeHTTP1WireHeaderOrderWant[i], value)
		}
	}
	req.ContentLength = int64(len(testClaudeBody))
	return req, nil
}

// mustClaudeRequest builds the claude wire request, failing the test on a build error.
func mustClaudeRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := claudeWireRequest(url)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	return req
}

// orderedTransport is the production dial wiring with the order function injected, so
// the byte contract can be pinned without touching settings storage.
func orderedTransport(order requestHeaderOrderFunc) *http.Transport {
	tr := &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 2}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return newOrderedRequestConn(conn, order), nil
	}
	return tr
}

// wireOrderFunc adapts the pure target -> order lookup to the wrapper's
// (method, requestTarget) hook signature.
func wireOrderFunc() requestHeaderOrderFunc {
	return func(_, requestTarget string) []string { return http1WireHeaderOrderForTarget(requestTarget) }
}

func readHTTP1HeaderBlock(br *bufio.Reader) ([]string, error) {
	var lines []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return lines, err
		}
		lines = append(lines, line)
		if line == "\r\n" {
			return lines, nil
		}
	}
}

// TestPlainHTTP1EmitsClaudeWireHeaderOrder is the byte-level self-check for the
// plaintext HTTP/1.1 leg: a real request through a real net/http transport over a
// loopback socket, asserting the request line + 21 header lines are byte-for-byte
// the genuine-claude-cli sequence — order, name casing and the ADDED
// `Connection: keep-alive` included.
func TestPlainHTTP1EmitsClaudeWireHeaderOrder(t *testing.T) {
	ln := listenLoopback(t)
	defer ln.Close()

	got := roundTripCaptureBlock(t, orderedTransport(wireOrderFunc()), mustClaudeRequest(t, "http://"+ln.Addr().String()+"/v1/messages?beta=true"), ln)
	want := []string{
		"POST /v1/messages?beta=true HTTP/1.1\r\n",
		"Accept: application/json\r\n", "Authorization: Bearer test-key\r\n",
		"Content-Type: application/json\r\n", "User-Agent: " + testClaudeCLIUA + "\r\n",
		"X-Claude-Code-Session-Id: " + testClaudeSessionID + "\r\n", "X-Stainless-Arch: x64\r\n",
		"X-Stainless-Lang: js\r\n", "X-Stainless-OS: Windows\r\n",
		"X-Stainless-Package-Version: 0.70.0\r\n", "X-Stainless-Retry-Count: 0\r\n",
		"X-Stainless-Runtime: node\r\n", "X-Stainless-Runtime-Version: v22.14.0\r\n",
		"X-Stainless-Timeout: 600\r\n", "anthropic-beta: oauth-2025-04-20\r\n",
		"anthropic-dangerous-direct-browser-access: true\r\n", "anthropic-version: 2023-06-01\r\n",
		"x-app: cli\r\n", "Connection: keep-alive\r\n", // ADDED by the rewriter: Go never emits it
		"Host: " + ln.Addr().String() + "\r\n", "Accept-Encoding: gzip, deflate, br, zstd\r\n",
		fmt.Sprintf("Content-Length: %d\r\n", len(testClaudeBody)),
		"\r\n",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plaintext HTTP/1.1 request block mismatch:\n got=%q\nwant=%q", got, want)
	}
}

// TestPlainHTTP1OrderingDisabledKeepsGoCanonicalOrder is the anti-regression guard
// for the switch: with the rewriter inert (what the production hook returns when the
// setting is off) the outbound bytes must be IDENTICAL to a stock net/http transport.
// Asserted against a real un-wrapped transport rather than a hand-written copy of
// Go's order, which would rot with the toolchain.
func TestPlainHTTP1OrderingDisabledKeepsGoCanonicalOrder(t *testing.T) {
	inert := func(method, requestTarget string) []string { return nil }
	lnStock, lnOurs := listenLoopback(t), listenLoopback(t)
	defer lnStock.Close()
	defer lnOurs.Close()

	stock := roundTripCaptureBlock(t, &http.Transport{DisableCompression: true}, mustClaudeRequest(t, "http://"+lnStock.Addr().String()+"/v1/messages?beta=true"), lnStock)
	ours := roundTripCaptureBlock(t, orderedTransport(inert), mustClaudeRequest(t, "http://"+lnOurs.Addr().String()+"/v1/messages?beta=true"), lnOurs)

	// Only Host differs between the two listeners (its ephemeral port), so normalise
	// the address and demand a byte-for-byte match of everything else.
	norm := func(block []string, addr string) []string {
		out := make([]string, len(block))
		for i, line := range block {
			out[i] = strings.ReplaceAll(line, addr, "HOST")
		}
		return out
	}
	if !reflect.DeepEqual(norm(stock, lnStock.Addr().String()), norm(ours, lnOurs.Addr().String())) {
		t.Fatalf("inert rewriter changed outbound bytes:\n stock=%q\n  ours=%q", stock, ours)
	}
	// The stock block must NOT already be the target order, or the guard passes vacuously.
	if !strings.HasPrefix(stock[1], "Host: ") {
		t.Fatalf("unexpected stock Go header order (expected Host first): %q", stock)
	}
	for _, line := range stock {
		if strings.HasPrefix(line, "Connection: ") {
			t.Fatalf("stock Go unexpectedly emitted a Connection header: %q", stock)
		}
	}
}

// chunkedExchange is what captureChunkedExchange saw on one pooled connection.
type chunkedExchange struct {
	firstBlock  []string
	body        string
	secondBlock []string
}

// captureChunkedExchange accepts one connection, captures the first header block,
// decodes the chunked body with Go's own decoder (a tracker bug would corrupt the
// body, not merely mis-order headers), answers that request, then captures the NEXT
// request's header block on the same connection.
func captureChunkedExchange(ln net.Listener) (chunkedExchange, error) {
	var out chunkedExchange
	conn, err := ln.Accept()
	if err != nil {
		return out, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReader(conn)
	if out.firstBlock, err = readHTTP1HeaderBlock(br); err != nil {
		return out, err
	}
	body, err := io.ReadAll(httputil.NewChunkedReader(br))
	if err != nil {
		return out, err
	}
	out.body = string(body)
	// The terminating zero-length chunk leaves the trailer section (here: a bare CRLF)
	// unread; consuming it positions the stream at the next request.
	if _, err = readHTTP1HeaderBlock(br); err != nil {
		return out, err
	}
	if _, err = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")); err != nil {
		return out, err
	}
	if out.secondBlock, err = readHTTP1HeaderBlock(br); err != nil {
		return out, err
	}
	_, err = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
	return out, err
}

// TestPlainHTTP1ReordersSecondRequestAfterChunkedBody proves the rewrite stays safe
// on a reused connection: the chunked body is located exactly, so the NEXT request's
// header block is reordered while every body byte is passed through verbatim.
func TestPlainHTTP1ReordersSecondRequestAfterChunkedBody(t *testing.T) {
	const chunkedBody = `{"model":"claude-opus-5-5","stream":true}`

	ln := listenLoopback(t)
	defer ln.Close()
	resultCh := make(chan chunkedExchange, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := captureChunkedExchange(ln)
		resultCh <- out
		errCh <- err
	}()

	client := &http.Client{Transport: orderedTransport(wireOrderFunc())}
	base := "http://" + ln.Addr().String() + "/v1/messages?beta=true"

	// First request: unknown body length => Go frames it as chunked. Second: the same
	// pooled connection with a Content-Length body.
	first := mustClaudeRequest(t, base)
	first.Body = io.NopCloser(strings.NewReader(chunkedBody))
	first.ContentLength = -1
	first.Header.Del("Content-Length")
	for i, req := range []*http.Request{first, mustClaudeRequest(t, base)} {
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("round trip %d: %v", i+1, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	var out chunkedExchange
	select {
	case out = <-resultCh:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the captured chunked exchange")
	}
	if err := <-errCh; err != nil {
		t.Fatalf("capture: %v", err)
	}

	// The chunked request carries no Content-Length (Go frames it with
	// Transfer-Encoding, which lands after the listed headers); the second does.
	chunkedWant := append(append([]string{}, claudeHTTP1WireHeaderOrderWant[:20]...), "Transfer-Encoding")
	for i, tc := range []struct {
		label string
		block []string
		want  []string
	}{
		{"chunked request", out.firstBlock, chunkedWant},
		{"second request on the reused connection", out.secondBlock, claudeHTTP1WireHeaderOrderWant},
	} {
		// Names as they appeared on the wire, so this also asserts the casing rewrite.
		names := wireHeaderNames(tc.block)
		if !reflect.DeepEqual(names, tc.want) {
			t.Fatalf("case %d (%s): header order mismatch\n got=%v\nwant=%v", i, tc.label, names, tc.want)
		}
	}
	if out.body != chunkedBody {
		t.Fatalf("chunked body was modified in transit: %q", out.body)
	}
}

// TestHTTP1WireHeaderOrderTargetSelection pins which legs the rewrite covers:
// /v1/responses codex, /v1/messages claude (origin-form and proxy absolute-form),
// and nil for every other path, which is passed through as Go serialised it.
func TestHTTP1WireHeaderOrderTargetSelection(t *testing.T) {
	cases := []struct {
		name   string
		target string
		want   []string
	}{
		{"claude origin-form", "/v1/messages?beta=true", claudeHTTP1WireHeaderOrder},
		{"claude count_tokens", "/v1/messages/count_tokens", claudeHTTP1WireHeaderOrder},
		{"claude via http proxy absolute-form", "http://upstream.example/v1/messages?beta=true", claudeHTTP1WireHeaderOrder},
		{"codex responses", "/v1/responses", codexHTTP1WireHeaderOrder},
		{"codex responses via http proxy absolute-form", "http://upstream.example/v1/responses", codexHTTP1WireHeaderOrder},
		{"other path untouched", "/v1/chat/completions", nil},
		{"root untouched", "/healthz", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := http1WireHeaderOrderForTarget(tc.target); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("target %q: got %v want %v", tc.target, got, tc.want)
			}
		})
	}
}

// TestCodexHTTP1WireHeaderOrderIsTheCaptured16Items guards the codex table itself so
// a future edit cannot silently drop, reorder or re-case an entry. The insertion is
// head-only: the two exclusive-field filters lead, and the rest of the block keeps the
// captured order with x-openai-internal-codex-responses-lite in its slot. The h2
// codex table — a different contract for a different layer — is pinned separately.
func TestCodexHTTP1WireHeaderOrderIsTheCaptured16Items(t *testing.T) {
	if !reflect.DeepEqual(codexHTTP1WireHeaderOrder, codexHTTP1WireHeaderOrderWant) {
		t.Fatalf("codexHTTP1WireHeaderOrder drifted from the captured 16-item sequence:\n got=%v\nwant=%v",
			codexHTTP1WireHeaderOrder, codexHTTP1WireHeaderOrderWant)
	}
	if len(codexHTTP1WireHeaderOrder) != 16 {
		t.Fatalf("codex HTTP/1.1 wire block must be exactly 16 items, got %d", len(codexHTTP1WireHeaderOrder))
	}
	for i, name := range codexHTTP1WireHeaderOrder {
		if name != strings.ToLower(name) {
			t.Fatalf("codex HTTP/1.1 wire name %d must be lowercase, got %q", i, name)
		}
	}
	if head := codexHTTP1WireHeaderOrder[:2]; !reflect.DeepEqual(head, []string{"x-codex-exclude-stream-fields", "x-codex-exclude"}) {
		t.Fatalf("codex HTTP/1.1 wire block must open with the two exclusive-field filters, got %v", head)
	}
	if !reflect.DeepEqual(codexHTTP1WireHeaderOrder[2:], codexHTTP1WireHeaderOrderLegacyWant) {
		t.Fatalf("codex HTTP/1.1 wire block drifted from the captured 14-item tail:\n got=%v\nwant=%v",
			codexHTTP1WireHeaderOrder[2:], codexHTTP1WireHeaderOrderLegacyWant)
	}
	if last := codexHTTP1WireHeaderOrder[15]; last != "content-length" {
		t.Fatalf("codex HTTP/1.1 wire block must end with content-length, got %q", last)
	}
	if !reflect.DeepEqual(codexCanonicalHeaderOrder, []string{
		"x-codex-exclude-stream-fields", "x-codex-exclude", "x-codex-beta-features",
		"x-codex-window-id", "x-codex-turn-metadata", "x-openai-internal-codex-responses-lite",
		"x-client-request-id", "session-id", "thread-id", "accept", "content-type",
		"authorization", "originator", "user-agent",
	}) {
		t.Fatalf("codexCanonicalHeaderOrder (h2 path) must carry the filters first, got %v", codexCanonicalHeaderOrder)
	}
	if codexCanonicalHeaderOrder[5] != "x-openai-internal-codex-responses-lite" {
		t.Fatalf("the lite header must keep its slot at position 6, got %v", codexCanonicalHeaderOrder)
	}
}

// testCodexBody is the request body used by the codex wire-order round trips.
const testCodexBody = `{"model":"gpt-5.6-sol","stream":true}`

// codexWireHeaderValues lists the codex business headers in REVERSE of the captured
// wire order (the two exclusive-field filters last, so they are set FIRST on the
// http.Header), through Go's CANONICAL spelling, so a passing round trip proves both
// the reordering and the lowercase rewrite happened on the wire.
var codexWireHeaderValues = []struct{ key, value string }{
	{"User-Agent", "codex_exec/0.161.0 (Ubuntu 24.04.1; x86_64) unknown (codex_exec; 0.161.0)"},
	{"Originator", "codex_exec"}, {"Authorization", "Bearer test-key"},
	{"Content-Type", "application/json"}, {"Accept", "text/event-stream"},
	{"Thread-Id", "019e8d7b-0690-7a91-a60f-b642269c3439"},
	{"Session-Id", "019e8d7b-0690-7a91-a60f-b642269c3439"},
	{"X-Client-Request-Id", "019e8d7b-0690-7a91-a60f-b642269c3439"},
	{"X-Openai-Internal-Codex-Responses-Lite", "true"}, {"X-Codex-Turn-Metadata", `{"turn_id":"t"}`},
	{"X-Codex-Window-Id", "019e8d7b-0690-7a91-a60f-b642269c3439:0"},
	{"X-Codex-Beta-Features", "remote_compaction_v2"},
	{"X-Codex-Exclude", "turn_context"}, {"X-Codex-Exclude-Stream-Fields", "true"},
}

// codexWireRequest builds the codex request; withFilters=false drops the two
// exclusive-field filters, which is the pre-upgrade shape that must stay identical.
func codexWireRequest(withFilters bool, url string) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(testCodexBody))
	if err != nil {
		return nil, err
	}
	for _, kv := range codexWireHeaderValues {
		if !withFilters && (kv.key == "X-Codex-Exclude" || kv.key == "X-Codex-Exclude-Stream-Fields") {
			continue
		}
		req.Header.Set(kv.key, kv.value)
	}
	req.ContentLength = int64(len(testCodexBody))
	return req, nil
}

// mustCodexRequest builds the codex wire request, failing the test on a build error.
func mustCodexRequest(t *testing.T, withFilters bool, url string) *http.Request {
	t.Helper()
	req, err := codexWireRequest(withFilters, url)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	return req
}

// TestPlainHTTP1EmitsCodexWireHeaderOrder is the byte-level self-check for the codex
// plaintext leg. With both exclusive-field filters present they must arrive at
// positions 1-2, ahead of x-codex-beta-features, with host/content-length closing the
// block and NO synthesized Connection header (the real CLI sends none). Without them
// the block must stay byte-for-byte the pre-upgrade 14-item sequence — so both cases
// compare the FULL captured block (request line, every name and value, closing CRLF)
// against a literal built here, not against a name list.
func TestPlainHTTP1EmitsCodexWireHeaderOrder(t *testing.T) {
	// legacyBlock is the pre-upgrade wire block as captured, values included.
	legacyBlock := func(addr string) []string {
		return []string{
			"POST /v1/responses HTTP/1.1\r\n",
			"x-codex-beta-features: remote_compaction_v2\r\n",
			"x-codex-window-id: 019e8d7b-0690-7a91-a60f-b642269c3439:0\r\n",
			`x-codex-turn-metadata: {"turn_id":"t"}` + "\r\n",
			"x-openai-internal-codex-responses-lite: true\r\n",
			"x-client-request-id: 019e8d7b-0690-7a91-a60f-b642269c3439\r\n",
			"session-id: 019e8d7b-0690-7a91-a60f-b642269c3439\r\n",
			"thread-id: 019e8d7b-0690-7a91-a60f-b642269c3439\r\n",
			"accept: text/event-stream\r\n",
			"content-type: application/json\r\n",
			"authorization: Bearer test-key\r\n",
			"originator: codex_exec\r\n",
			"user-agent: codex_exec/0.161.0 (Ubuntu 24.04.1; x86_64) unknown (codex_exec; 0.161.0)\r\n",
			"host: " + addr + "\r\n",
			fmt.Sprintf("content-length: %d\r\n", len(testCodexBody)),
			"\r\n",
		}
	}

	for _, tc := range []struct {
		name        string
		withFilters bool
	}{
		{"captured 16-item block", true},
		{"legacy block unchanged without the filters", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := listenLoopback(t)
			defer ln.Close()
			got := roundTripCaptureBlock(t, orderedTransport(wireOrderFunc()), mustCodexRequest(t, tc.withFilters, "http://"+ln.Addr().String()+"/v1/responses"), ln)

			want := legacyBlock(ln.Addr().String())
			if tc.withFilters {
				want = append([]string{want[0], "x-codex-exclude-stream-fields: true\r\n", "x-codex-exclude: turn_context\r\n"}, want[1:]...)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("codex plaintext HTTP/1.1 block mismatch:\n got=%q\nwant=%q", got, want)
			}
			for _, line := range got {
				if strings.HasPrefix(strings.ToLower(line), "connection:") {
					t.Fatalf("codex leg must not emit a Connection header, got %q", line)
				}
			}
			if !tc.withFilters {
				return
			}
			names := wireHeaderNames(got)
			if names[0] != "x-codex-exclude-stream-fields" || names[1] != "x-codex-exclude" || names[2] != "x-codex-beta-features" {
				t.Fatalf("exclusive-field filters must hold positions 1-2 ahead of x-codex-beta-features, got %v", names)
			}
		})
	}
}

// TestClaudeHTTP1WireHeaderOrderIsTheCaptured21Items guards the table itself, so a
// future edit cannot silently drop or reorder an entry. It also pins that the h2
// table — a different contract for a different layer — was not touched by this change.
func TestClaudeHTTP1WireHeaderOrderIsTheCaptured21Items(t *testing.T) {
	if !reflect.DeepEqual(claudeHTTP1WireHeaderOrder, claudeHTTP1WireHeaderOrderWant) {
		t.Fatalf("claudeHTTP1WireHeaderOrder drifted from the captured 21-item sequence:\n got=%v\nwant=%v",
			claudeHTTP1WireHeaderOrder, claudeHTTP1WireHeaderOrderWant)
	}
	if len(claudeCanonicalHeaderOrder) != 18 || claudeCanonicalHeaderOrder[17] != "accept-encoding" {
		t.Fatalf("claudeCanonicalHeaderOrder (h2 path) must stay unchanged, got %v", claudeCanonicalHeaderOrder)
	}
	for _, name := range claudeCanonicalHeaderOrder {
		if name != strings.ToLower(name) {
			t.Fatalf("claudeCanonicalHeaderOrder must stay lowercase for the h2 path, got %q", name)
		}
	}
}

// TestPlainHTTP1OrderingDefaultsOn asserts the switch ships enabled, so a fresh
// install and a database that never stored the key both emit the captured order.
func TestPlainHTTP1OrderingDefaultsOn(t *testing.T) {
	if !upstreamHTTP1HeaderOrderEnabled() {
		t.Fatal("plaintext HTTP/1.1 header-order rewrite must default to on")
	}
	order := http1RequestHeaderOrder(http.MethodPost, "/v1/messages?beta=true")
	if !reflect.DeepEqual(order, claudeHTTP1WireHeaderOrder) {
		t.Fatalf("with the switch on the /messages order must be the captured 21 items, got %v", order)
	}
}

// TestPlainHTTP1OpaqueConnPassesTLSLikeBytesThrough pins the scope guard: a
// connection whose first bytes are not an HTTP method token (a TLS ClientHello
// record, h2 ciphertext) must latch to pass-through, so encrypted streams are never
// buffered or rewritten.
func TestPlainHTTP1OpaqueConnPassesTLSLikeBytesThrough(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	ordered := newOrderedRequestConn(client, func(method, requestTarget string) []string {
		t.Fatalf("order function must not be consulted for non-HTTP bytes (method=%q target=%q)", method, requestTarget)
		return nil
	})

	// A TLS 1.0+ handshake record header starts with 0x16, which is not an HTTP token
	// char, followed by ciphertext that happens to contain a CRLFCRLF sequence.
	payload := append([]byte{0x16, 0x03, 0x01, 0x00, 0x05}, []byte("ab\r\n\r\ncd")...)
	readCh := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(server, buf); err != nil {
			readCh <- nil
			return
		}
		readCh <- buf
	}()

	if _, err := ordered.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := <-readCh; !reflect.DeepEqual(got, payload) {
		t.Fatalf("non-HTTP bytes were altered:\n got=%q\nwant=%q", got, payload)
	}
	conn, ok := ordered.(*orderedRequestConn)
	if !ok || !conn.opaque {
		t.Fatal("connection did not latch to pass-through after non-HTTP bytes")
	}
}

// roundTripCaptureBlock sends req through tr to the caller-owned listener ln and
// returns the raw request header block exactly as it arrived on the wire.
func roundTripCaptureBlock(t *testing.T, tr http.RoundTripper, req *http.Request, ln net.Listener) []string {
	t.Helper()
	linesCh := make(chan []string, 1)
	errCh := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			linesCh <- nil
			errCh <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		lines, err := readHTTP1HeaderBlock(bufio.NewReader(conn))
		linesCh <- lines
		errCh <- err
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
	}()

	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	select {
	case lines := <-linesCh:
		if err := <-errCh; err != nil {
			t.Fatalf("read header block: %v", err)
		}
		return lines
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the captured request header block")
		return nil
	}
}
