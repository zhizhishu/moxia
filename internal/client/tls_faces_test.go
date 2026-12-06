package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

// Captured wire expectations for both faces (no SNI: every test dials an IP).
var codexFaceCiphers = []uint16{0x1302, 0x1301, 0x1303, 0xc02c, 0xc02b, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff}
var codexFaceExtTypes = []uint16{43, 16, 51, 23, 13, 35, 11, 10, 45, 5}
var codexFaceSigAlgs = []uint16{0x0503, 0x0403, 0x0603, 0x0807, 0x0806, 0x0805, 0x0804, 0x0601, 0x0501, 0x0401, 0x0904, 0x0905, 0x0906}
var codexFaceGroups = []uint16{0x11ec, 0x001d, 0x0017, 0x0018}

// The Claude face advertises Ed25519 (0x0807) and ecdsa_secp521r1_sha512
// (0x0603) immediately before rsa_pkcs1_sha1, matching OpenSSL's default order.
var claudeFaceCiphers = []uint16{0x1301, 0x1302, 0x1303, 0xc02b, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8, 0xc009, 0xc013, 0xc00a, 0xc014, 0x009c, 0x009d, 0x002f, 0x0035}
var claudeFaceExtTypes = []uint16{23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43}
var claudeFaceSigAlgs = []uint16{0x0403, 0x0804, 0x0401, 0x0503, 0x0805, 0x0501, 0x0806, 0x0601, 0x0807, 0x0603, 0x0201}
var claudeFaceGroups = []uint16{0x11ec, 0x001d, 0x0017, 0x0018}

var faceKeyShareGroups = []uint16{0x11ec, 0x001d}

// wantFace pins one face resolution: the family plus whether the spec is nil
// (nil means "keep utls.HelloChrome_Auto").
func wantFace(t *testing.T, label, family, wantFamily string, isNil, wantNil bool) {
	t.Helper()
	if family != wantFamily {
		t.Fatalf("%s: family = %q, want %q", label, family, wantFamily)
	}
	if isNil != wantNil {
		t.Fatalf("%s: spec nil = %v, want %v", label, isNil, wantNil)
	}
}

// TestClientHelloFaceSelection pins which CLI face each API path wears and that
// the per-request override (WithTLSFace, used by the relay for a Chat channel's
// cloak shape) resolves that family's spec. /responses is codex, /messages is
// claude, everything else keeps the Chrome default; an empty override clears the
// face, so a stray value can never select an undefined one.
func TestClientHelloFaceSelection(t *testing.T) {
	for _, tc := range []struct {
		path   string
		family string
		isNil  bool
	}{
		{"/v1/responses", tlsFaceCodex, false},
		{"/responses", tlsFaceCodex, false},
		{"/v1/messages", tlsFaceClaude, false},
		{"/v1/messages/count_tokens", tlsFaceClaude, false},
		{"/v1/chat/completions", tlsFaceChrome, true},
		{"/v1/models", tlsFaceChrome, true},
	} {
		spec, family := clientHelloSpecForPath(tc.path)
		wantFace(t, "path "+tc.path, family, tc.family, spec == nil, tc.isNil)
	}

	for _, tc := range []struct {
		override string
		family   string
		isNil    bool
	}{
		{"claude", tlsFaceClaude, false},
		{"codex", tlsFaceCodex, false},
		{"", tlsFaceChrome, true},
	} {
		ctx := WithTLSFace(context.Background(), tc.override)
		if got := tlsFaceFromContext(ctx); got != tc.override {
			t.Fatalf("override %q not carried on the request context: got %q", tc.override, got)
		}
		spec, family := clientHelloSpecForFamily(tlsFaceFromContext(ctx))
		wantFace(t, fmt.Sprintf("override %q", tc.override), family, tc.family, spec == nil, tc.isNil)
	}
}

// capturedClientHello is the parsed wire shape of one ClientHello.
type capturedClientHello struct {
	ciphers    []uint16
	extTypes   []uint16
	alpn       []string
	sni        []string
	groups     []uint16
	sigAlgs    []uint16
	shareGrps  []uint16
	sessionLen int
	fields     []chField
}

// chField is one ClientHello extension: its wire type and payload bytes.
type chField struct {
	typ  uint16
	data []byte
}

func be16(b []byte) int { return int(b[0])<<8 | int(b[1]) }

// parseClientHello parses one captured TLS record into its wire shape. ok is
// false when the record is not one complete ClientHello — a hello split across
// TLS records must be reported, never sliced out of range.
func parseClientHello(rec []byte) (*capturedClientHello, bool) {
	if len(rec) < 9 || rec[0] != 0x16 {
		return nil, false
	}
	hsLen := int(rec[6])<<16 | int(rec[7])<<8 | int(rec[8]) // handshake body, 4-byte header excluded
	if len(rec) < 9+hsLen {
		return nil, false
	}
	ch := rec[9 : 9+hsLen]
	if len(ch) < 35 {
		return nil, false
	}
	pos := 35 + int(ch[34])         // legacy_version(2) random(32) session_id_len(1) session_id
	end := pos + 2 + be16(ch[pos:]) // cipher_suites: length(2) + suites
	out := &capturedClientHello{sessionLen: int(ch[34])}
	for i := pos + 2; i < end; i += 2 {
		out.ciphers = append(out.ciphers, uint16(be16(ch[i:])))
	}
	pos = end
	pos += 1 + int(ch[pos])        // compression_methods
	end = pos + 2 + be16(ch[pos:]) // extensions length
	pos += 2
	for pos < end {
		typ, size := uint16(be16(ch[pos:])), be16(ch[pos+2:])
		d := ch[pos+4 : pos+4+size]
		out.extTypes = append(out.extTypes, typ)
		out.fields = append(out.fields, chField{typ: typ, data: d})
		switch typ {
		case 0: // server_name
			for p, limit := 2, 2+be16(d); p < limit; {
				nameLen := be16(d[p+1:])
				if d[p] == 0 {
					out.sni = append(out.sni, string(d[p+3:p+3+nameLen]))
				}
				p += 3 + nameLen
			}
		case 16: // ALPN
			for p, limit := 2, 2+be16(d); p < limit; {
				protoLen := int(d[p])
				out.alpn = append(out.alpn, string(d[p+1:p+1+protoLen]))
				p += 1 + protoLen
			}
		case 10: // supported groups
			for i, limit := 2, 2+be16(d); i < limit; i += 2 {
				out.groups = append(out.groups, uint16(be16(d[i:])))
			}
		case 13: // signature algorithms
			for i, limit := 2, 2+be16(d); i < limit; i += 2 {
				out.sigAlgs = append(out.sigAlgs, uint16(be16(d[i:])))
			}
		case 51: // key share
			for p, limit := 2, 2+be16(d); p < limit; {
				keyLen := be16(d[p+2:])
				out.shareGrps = append(out.shareGrps, uint16(be16(d[p:])))
				p += 4 + keyLen
			}
		}
		pos += 4 + size
	}
	return out, true
}

// parseClientHelloRecord is the test-facing parse: a record that is not one
// complete ClientHello fails the test instead of yielding a truncated shape.
func parseClientHelloRecord(t *testing.T, rec []byte) *capturedClientHello {
	t.Helper()
	hello, ok := parseClientHello(rec)
	if !ok {
		t.Fatalf("not a complete ClientHello record: % x", rec[:min(9, len(rec))])
	}
	return hello
}

// clientHelloRecord wraps a ClientHello body (TLS 1.2 version, zeroed random,
// empty session id, one cipher suite, null compression) around extensions.
func clientHelloRecord(t *testing.T, extensions []byte) []byte {
	t.Helper()
	var body []byte
	body = append(body, 0x03, 0x03)             // legacy_version
	body = append(body, make([]byte, 32)...)    // random
	body = append(body, 0x00)                   // session id length
	body = append(body, 0x00, 0x02, 0x13, 0x01) // cipher suites: len 2, TLS_AES_128_GCM_SHA256
	body = append(body, 0x01, 0x00)             // compression: len 1, null
	body = append(body, byte(len(extensions)>>8), byte(len(extensions)))
	body = append(body, extensions...)
	rec := []byte{0x16, 0x03, 0x03, byte((len(body) + 4) >> 8), byte(len(body) + 4), 0x01}
	rec = append(rec, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
	return append(rec, body...)
}

// TestClientHelloParserRegressions pins both hand-built record facts the byte
// tests rely on: a final zero-length extension survives the walk (the old
// 9+hsLen-4 slice dropped its last four bytes and then ran past the slice), and
// keyShareRawBytes reads the exact ClientHello body while a truncated record
// yields nil instead of a panic (spare cap is what hid the old slice bug, so the
// short copy is exact-size on purpose).
func TestClientHelloParserRegressions(t *testing.T) {
	t.Run("final_empty_extension", func(t *testing.T) {
		hello := parseClientHelloRecord(t, clientHelloRecord(t, []byte{0x00, 0x17, 0x00, 0x00}))
		wantSlice(t, "extension types", hello.extTypes, []uint16{23})
		if hello.sessionLen != 0 {
			t.Fatalf("session id length = %d, want 0", hello.sessionLen)
		}
	})

	t.Run("key_share_payload_and_truncation", func(t *testing.T) {
		key := bytes.Repeat([]byte{0xa5}, 32)
		ks := []byte{0x00, 0x00, 0x00, 0x1d, 0x00, byte(len(key))} // client_shares len (patched), x25519, key len
		ks = append(ks, key...)
		ks[0], ks[1] = byte((len(ks)-2)>>8), byte(len(ks)-2)
		extensions := append([]byte{0x00, 0x33, byte(len(ks) >> 8), byte(len(ks))}, ks...)
		rec := clientHelloRecord(t, extensions)

		if got := keyShareRawBytes(t, rec); !bytes.Equal(got, ks) {
			t.Fatalf("key_share payload = % x, want % x", got, ks)
		}
		short := make([]byte, len(rec)-8)
		copy(short, rec)
		if got := keyShareRawBytes(t, short); got != nil {
			t.Fatalf("truncated record: got %d bytes, want nil", len(got))
		}
	})
}

// keyShareRawBytes returns the raw key_share extension payload from a captured
// ClientHello record (nil when absent or when the record is incomplete).
func keyShareRawBytes(t *testing.T, rec []byte) []byte {
	t.Helper()
	hello, ok := parseClientHello(rec)
	if !ok {
		return nil
	}
	for _, f := range hello.fields {
		if f.typ == 51 {
			return append([]byte(nil), f.data...)
		}
	}
	return nil
}

// replayConn feeds already-read bytes back to a tls.Server before delegating to
// the live connection.
type replayConn struct {
	net.Conn
	pending []byte
}

func (c *replayConn) Read(p []byte) (int, error) {
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// readClientHelloRecords reads whole TLS records off conn until the ClientHello
// handshake message is complete, returning the raw bytes consumed.
func readClientHelloRecords(t *testing.T, conn net.Conn) []byte {
	t.Helper()
	var buf []byte
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		hdr := make([]byte, 5)
		if _, err := io.ReadFull(conn, hdr); err != nil {
			t.Fatalf("read record header: %v", err)
		}
		body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
		if _, err := io.ReadFull(conn, body); err != nil {
			t.Fatalf("read record body: %v", err)
		}
		buf = append(append(buf, hdr...), body...)
		if len(buf) < 9 {
			continue
		}
		if hsLen := int(buf[6])<<16 | int(buf[7])<<8 | int(buf[8]); len(buf) >= 9+hsLen {
			return buf
		}
	}
}

// captureFaceTLS serves ONE TLS connection on ln: it captures the ClientHello,
// replays those bytes into crypto/tls, handshakes with nextProtos and then hands
// the established connection to serve (nil = capture only).
func captureFaceTLS(t *testing.T, ln net.Listener, pair tls.Certificate, nextProtos []string, serve func(*tls.Conn)) <-chan []byte {
	t.Helper()
	helloCh := make(chan []byte, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		hello := readClientHelloRecords(t, raw)
		helloCh <- hello
		replay := &replayConn{Conn: raw, pending: hello}
		_ = raw.SetReadDeadline(time.Time{})
		conn := tls.Server(replay, &tls.Config{Certificates: []tls.Certificate{pair}, NextProtos: nextProtos})
		if err := conn.Handshake(); err != nil {
			return
		}
		if serve != nil {
			serve(conn)
		}
		_ = conn.Close()
	}()
	return helloCh
}

// recvHello waits for one captured ClientHello.
func recvHello(t *testing.T, ch <-chan []byte) []byte {
	t.Helper()
	select {
	case hello := <-ch:
		return hello
	case <-time.After(10 * time.Second):
		t.Fatal("no ClientHello captured")
		return nil
	}
}

// wantSlice pins one slice field of a parsed ClientHello; the label keeps the
// per-field failure diagnostics the individual checks used to carry.
func wantSlice[T comparable](t *testing.T, label string, got, want []T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s mismatch:\n got=%v\nwant=%v", label, got, want)
	}
}

// serveHTTP1OK answers exactly one HTTP/1.1 request with a tiny 200.
func serveHTTP1OK(conn *tls.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	_ = req.Body.Close()
	_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nhi"))
}

// serveH2 answers one HTTP/2 connection over the established TLS conn.
func serveH2(conn *tls.Conn) {
	(&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})})
}

// roundTripFace drives one request through the full round tripper against ln
// and returns the captured ClientHello with the response's status, HTTP major
// version and body.
func roundTripFace(t *testing.T, ln net.Listener, pair tls.Certificate, nextProtos []string, path string, serve func(*tls.Conn)) (*capturedClientHello, int, int, string) {
	helloCh := captureFaceTLS(t, ln, pair, nextProtos, serve)
	rt := newFaceTestRoundTripper(t)
	req, err := http.NewRequest(http.MethodPost, "https://"+ln.Addr().String()+path, strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("%s roundtrip: %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return parseClientHelloRecord(t, recvHello(t, helloCh)), resp.StatusCode, resp.ProtoMajor, string(body)
}

// listenLoopback opens the loopback listener the capture server accepts on.
func listenLoopback(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return ln
}

// genTestCert builds a throwaway self-signed ECDSA P-256 certificate for the
// capture servers.
func genTestCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "upstream.example"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"upstream.example", "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// newFaceTestRoundTripper builds a utlsRoundTripper dialing plain TCP (no proxy)
// and trusting the self-signed capture cert, so the real RoundTrip path (face
// routing, uTLS dial, h2/h1 selection) is exercised in-process.
func newFaceTestRoundTripper(t *testing.T) *utlsRoundTripper {
	t.Helper()
	fallback, err := clonedDefaultTransport()
	if err != nil {
		t.Fatalf("clone transport: %v", err)
	}
	fallback.Proxy = nil
	rt := newUTLSRoundTripper((&net.Dialer{Timeout: 10 * time.Second}).DialContext, fallback)
	rt.tlsConfigForHost = func(host string) *utls.Config {
		return &utls.Config{ServerName: host, InsecureSkipVerify: true}
	}
	return rt
}

// TestClaudeFaceClientHello drives the Claude face end to end: a /messages
// request through the full round tripper against a capture server (IP target, so
// no SNI) plus a hostname dial that must still prepend server_name. Both halves
// pin the captured business face — ciphers, extension order, ALPN http/1.1,
// groups, signature algorithms, key-share groups and the 32-byte session id.
func TestClaudeFaceClientHello(t *testing.T) {
	pair := genTestCert(t)

	t.Run("ip_target_round_trip", func(t *testing.T) {
		ln := listenLoopback(t)
		defer ln.Close()
		hello, status, proto, body := roundTripFace(t, ln, pair, nil, "/v1/messages", serveHTTP1OK)
		if status != http.StatusOK || proto != 1 || body != "hi" {
			t.Fatalf("claude face response: status=%d HTTP/%d body=%q", status, proto, body)
		}
		wantSlice(t, "claude face cipher suites", hello.ciphers, claudeFaceCiphers)
		wantSlice(t, "claude face extension order", hello.extTypes, claudeFaceExtTypes)
		wantSlice(t, "claude face ALPN", hello.alpn, []string{"http/1.1"})
		wantSlice(t, "claude face groups", hello.groups, claudeFaceGroups)
		wantSlice(t, "claude face signature algorithms", hello.sigAlgs, claudeFaceSigAlgs)
		wantSlice(t, "claude face key share groups", hello.shareGrps, faceKeyShareGroups)
		if hello.sessionLen != 32 {
			t.Fatalf("claude face session id length = %d, want 32", hello.sessionLen)
		}
	})

	t.Run("hostname_target_sends_sni", func(t *testing.T) {
		ln := listenLoopback(t)
		defer ln.Close()
		helloCh := captureFaceTLS(t, ln, pair, nil, nil)

		rt := newFaceTestRoundTripper(t)
		uConn, err := rt.dialUTLS(context.Background(), "tcp", ln.Addr().String(), "upstream.example", tlsFaceClaude, claudeCodeNodeClientHelloSpec())
		if err != nil {
			t.Fatalf("hostname dial failed: %v", err)
		}
		_ = uConn.Close()

		hello := parseClientHelloRecord(t, recvHello(t, helloCh))
		if len(hello.extTypes) == 0 || hello.extTypes[0] != 0 {
			t.Fatalf("hostname target must send server_name first, ext types = %v", hello.extTypes)
		}
		wantSlice(t, "hostname target SNI", hello.sni, []string{"upstream.example"})
		wantSlice(t, "hostname target extension order", hello.extTypes, append([]uint16{0}, claudeFaceExtTypes...))
		wantSlice(t, "hostname target cipher suites", hello.ciphers, claudeFaceCiphers)
	})
}

// sortedExtTypes returns a sorted copy of an extension-type list, for
// order-independent (multiset) comparison of a shuffled ClientHello.
func sortedExtTypes(exts []uint16) []uint16 {
	cp := append([]uint16(nil), exts...)
	slices.Sort(cp)
	return cp
}

// TestCodexFaceEmitsCapturedClientHello drives /responses requests through the
// full round tripper against a TLS+h2 server, captures each ClientHello, and
// asserts the codex face matches the captured genuine-CLI shape. The codex CLI
// reorders its extensions per connection from a fresh rustls order seed, so each
// dial is checked for a stable cipher/group/sig/ALPN/key-share shape, an
// identical extension multiset and membership in the rustls 0.23.45 seed space,
// while the raw extension order is expected to vary across dials.
func TestCodexFaceEmitsCapturedClientHello(t *testing.T) {
	const dials = 8
	pair := genTestCert(t)
	hellos := make([]*capturedClientHello, 0, dials)
	for i := 0; i < dials; i++ {
		ln := listenLoopback(t)
		t.Cleanup(func() { _ = ln.Close() })
		hello, status, proto, _ := roundTripFace(t, ln, pair, []string{"h2"}, "/v1/responses", serveH2)
		if status != http.StatusOK || proto != 2 {
			t.Fatalf("codex face response %d: status=%d HTTP/%d, want 200 over h2", i+1, status, proto)
		}
		hellos = append(hellos, hello)
	}

	// Ciphers, groups, sig algs and ALPN stay pinned; only the extension order
	// is randomized per connection. JA3 includes that order, so it differs
	// between connections — the invariants are the extension multiset and
	// membership in the rustls 0.23.45 reachable seed space, not any one order
	// and not equality with another independent random sample.
	wantExtSet := sortedExtTypes(codexFaceExtTypes)
	reachableOrders := rustlsReachableCodexOrders(t)
	orders := make(map[string]bool, dials)
	for i, hello := range hellos {
		wantSlice(t, fmt.Sprintf("codex face cipher suites (dial %d)", i+1), hello.ciphers, codexFaceCiphers)
		wantSlice(t, fmt.Sprintf("codex face ALPN (dial %d)", i+1), hello.alpn, []string{"h2", "http/1.1"})
		wantSlice(t, fmt.Sprintf("codex face groups (dial %d)", i+1), hello.groups, codexFaceGroups)
		wantSlice(t, fmt.Sprintf("codex face signature algorithms (dial %d)", i+1), hello.sigAlgs, codexFaceSigAlgs)
		wantSlice(t, fmt.Sprintf("codex face key share groups (dial %d)", i+1), hello.shareGrps, faceKeyShareGroups)
		if hello.sessionLen != 32 {
			t.Fatalf("codex face session id length = %d, want 32 (dial %d)", hello.sessionLen, i+1)
		}
		if got := sortedExtTypes(hello.extTypes); !reflect.DeepEqual(got, wantExtSet) {
			t.Fatalf("codex face extension multiset mismatch (dial %d):\n got=%v\nwant=%v", i+1, got, wantExtSet)
		}
		if !reachableOrders[fmt.Sprint(hello.extTypes)] {
			t.Fatalf("codex face extension order not reachable from the rustls 0.23.45 seed space (dial %d): %v", i+1, hello.extTypes)
		}
		t.Logf("codex dial %d raw extension order: %v", i+1, hello.extTypes)
		orders[fmt.Sprint(hello.extTypes)] = true
	}
	if len(orders) < 2 {
		t.Fatalf("codex face extension order never varied across %d dials (per-connection ordering missing): %v", dials, orders)
	}
}

// TestSpecForDialGivesFreshKeySharesPerDial regression-tests shared-spec
// poisoning: utls's ApplyPreset writes the generated key-share bytes into the
// spec's KeyShareExtension.Data in place, so a spec pinned by a long-lived
// caller (the per-family h1 transport closure) made every dial after the first
// send the first connection's public key with no matching private key — the TLS
// 1.3 handshake then aborted with internal_error. Two dials on the same spec
// object must both complete and present different key-share material.
func TestSpecForDialGivesFreshKeySharesPerDial(t *testing.T) {
	pair := genTestCert(t)
	ln := listenLoopback(t)
	defer ln.Close()

	rt := newFaceTestRoundTripper(t)
	spec := claudeCodeNodeClientHelloSpec()
	addr := ln.Addr().String()
	var hellos [2][]byte
	for i := range hellos {
		helloCh := captureFaceTLS(t, ln, pair, nil, nil)
		uConn, dialErr := rt.dialUTLS(context.Background(), "tcp", addr, "127.0.0.1", tlsFaceClaude, spec)
		if dialErr != nil {
			t.Fatalf("dial %d failed (shared-spec poisoning regression): %v", i+1, dialErr)
		}
		_ = uConn.Close()
		hellos[i] = recvHello(t, helloCh)
	}
	ks1 := keyShareRawBytes(t, hellos[0])
	ks2 := keyShareRawBytes(t, hellos[1])
	if len(ks1) == 0 || len(ks2) == 0 {
		t.Fatalf("missing key_share extension: ks1=%d ks2=%d", len(ks1), len(ks2))
	}
	if bytes.Equal(ks1, ks2) {
		t.Fatal("key-share material identical across dials — shared-spec poisoning regression")
	}
}
