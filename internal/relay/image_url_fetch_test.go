package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// The injected transport never opens a socket. Do not mark these subtests parallel.
type imageFetchMemoryTransport func(*http.Request) (*http.Response, error)

func (f imageFetchMemoryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func useImageFetchMemoryTransport(t *testing.T, f imageFetchMemoryTransport) {
	t.Helper()
	old := imageDownloadClient
	imageDownloadClient = &http.Client{Transport: f, CheckRedirect: checkImageRedirect}
	t.Cleanup(func() { imageDownloadClient = old })
}

func TestImageFetchSocketAddressPolicy(t *testing.T) {
	for _, addr := range []string{
		"0.0.0.0", "127.0.0.2", "10.0.0.1", "169.254.1.1", "::ffff:127.0.0.2",
		"224.0.0.1", "100.64.0.1", "192.0.0.1", "192.0.2.1", "198.18.0.1",
		"198.51.100.1", "203.0.113.1", "240.0.0.1", "::1", "::", "fe80::1",
		"fc00::1", "ff02::1", "2001:db8::1",
	} {
		if isPublicImageAddr(netip.MustParseAddr(addr)) || imageDownloadControl("tcp", net.JoinHostPort(addr, "443"), nil) == nil {
			t.Errorf("expected address classification to reject %s", addr)
		}
	}
	if imageDownloadControl("tcp", "placeholder.invalid:443", nil) == nil {
		t.Fatal("socket policy accepted an unresolved address")
	}
	if !isPublicImageAddr(netip.MustParseAddr("8.8.8.8")) || !isPublicImageAddr(netip.MustParseAddr("2606:4700::1")) {
		t.Fatal("public unicast addresses wrongly rejected")
	}
}

func TestImageFetchRedirectPolicy(t *testing.T) {
	previous := &http.Request{URL: &url.URL{Scheme: "https", Host: "previous.invalid"}}
	for _, tc := range []struct {
		scheme, host string
		user         *url.Userinfo
		hop          int
		ok           bool
	}{
		{"https", "next.invalid", nil, 5, true},
		{"https", "next.invalid", nil, 6, false},
		{"http", "next.invalid", nil, 1, false},
		{"https", "192.0.2.1", nil, 1, false},
		{"https", "10.0.0.1", nil, 1, false},
		{"https", "next.invalid", url.User("fixture-user"), 1, false},
		{"https", "", nil, 1, false},
		{"file", "next.invalid", nil, 1, false},
	} {
		via := make([]*http.Request, tc.hop)
		for i := range via {
			via[i] = previous
		}
		req := &http.Request{URL: &url.URL{Scheme: tc.scheme, Host: tc.host, User: tc.user}, Header: make(http.Header)}
		for _, key := range []string{"Authorization", "Cookie", "Referer"} {
			req.Header.Set(key, "placeholder")
		}
		err := checkImageRedirect(req, via)
		if (err == nil) != tc.ok || (tc.ok && len(req.Header) != 0) {
			t.Fatalf("unexpected redirect result: scheme=%s hop=%d err=%v", tc.scheme, tc.hop, err)
		}
	}
}

type imageFetchCountBody struct {
	size, read int
	closed     bool
}

func (b *imageFetchCountBody) Read(p []byte) (int, error) {
	n := min(len(p), b.size-b.read)
	if n == 0 {
		return 0, io.EOF
	}
	clear(p[:n])
	b.read += n
	return n, nil
}

func (b *imageFetchCountBody) Close() error { b.closed = true; return nil }

func TestImageFetchBudgetAndEarlyStop(t *testing.T) {
	const capBytes = maxDownloadedImageBytes
	for _, tc := range []struct {
		name               string
		size, budget, read int
		wantLarge          bool
	}{
		{"exact-cap", capBytes, capBytes, capBytes, false},
		{"over-cap", capBytes + 1, capBytes + 8, capBytes + 1, true},
		{"remaining", 9000, 16, 17, true},
		{"no-budget", 9000, 0, 0, true},
		{"empty", 0, 10, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			body := &imageFetchCountBody{size: tc.size}
			useImageFetchMemoryTransport(t, func(req *http.Request) (*http.Response, error) {
				calls++
				if len(req.Header) != 1 || req.Header.Get("User-Agent") != dbmodel.DefaultGenericUA {
					t.Fatalf("fresh image request must carry only the unified User-Agent, got %v", req.Header)
				}
				return &http.Response{StatusCode: 200, Body: body}, nil
			})
			raw, _, err := fetchPublicURLBytesBounded(context.Background(), "https://fixture.invalid/img", tc.budget)
			wantSuccess := tc.size > 0 && !tc.wantLarge
			if (err == nil) != wantSuccess || errors.Is(err, errImageDownloadTooLarge) != tc.wantLarge {
				t.Fatalf("unexpected budget outcome: %v", err)
			}
			if body.read != tc.read || (err != nil && len(raw) != 0) || (wantSuccess && len(raw) != tc.size) {
				t.Fatalf("read=%d returned=%d", body.read, len(raw))
			}
			if (tc.budget == 0 && calls != 0) || (tc.budget > 0 && (calls != 1 || !body.closed)) {
				t.Fatalf("calls=%d closed=%v", calls, body.closed)
			}
		})
	}
}

func TestImageFetchContextAndSanitizedErrors(t *testing.T) {
	const signed = "https://fixture.invalid/img?token=fixture-secret"
	parent, stop := context.WithTimeout(context.Background(), time.Second*5)
	defer stop()
	wantDeadline, _ := parent.Deadline()
	calls := 0
	useImageFetchMemoryTransport(t, func(req *http.Request) (*http.Response, error) {
		calls++
		got, ok := req.Context().Deadline()
		if !ok || !got.Equal(wantDeadline) {
			t.Fatal("shorter parent deadline was not inherited")
		}
		return nil, errors.New(signed)
	})
	cancelled, cancel := context.WithCancel(parent)
	cancel()
	if _, _, err := fetchPublicURLBytesBounded(cancelled, signed, 1); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatal("cancelled fetch should not enter the transport")
	}
	for _, raw := range []string{signed, "https://fixture-user:fixture-password@fixture.invalid/img?token=fixture-secret", "https://%xx/?token=fixture-secret"} {
		_, _, err := fetchPublicURLBytesBounded(parent, raw, 1)
		if err == nil || strings.ContainsAny(err.Error(), "?@") || strings.Contains(err.Error(), "fixture") {
			t.Fatal("fetch failure was missing or contained private URL data")
		}
	}
	if calls != 1 {
		t.Fatalf("expected one synthetic request, got %d", calls)
	}
}

func TestImageFetchVerifiedRastersAndLegacyOutput(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	var p, j, g bytes.Buffer
	if err := png.Encode(&p, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&j, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&g, img, nil); err != nil {
		t.Fatal(err)
	}
	webp, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw        []byte
		decl, want string
	}{
		{p.Bytes(), "", "image/png"}, {p.Bytes(), "APPLICATION/OCTET-STREAM; test=x", "image/png"},
		{j.Bytes(), "image/jpg", "image/jpeg"}, {g.Bytes(), "binary/octet-stream", "image/gif"},
		{webp, "image/webp", "image/webp"}, {p.Bytes(), "text/html", ""}, {j.Bytes(), "image/png", ""},
		{[]byte("PNG-BYTES-abc123"), "image/png", ""}, {p.Bytes()[:8], "image/png", ""},
	} {
		mime, err := sniffVerifiedRasterMime(tc.raw, tc.decl)
		if mime != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("decl=%q want=%q mime=%q err=%v", tc.decl, tc.want, mime, err)
		}
	}
	raw, decl := p.Bytes(), "application/octet-stream"
	useImageFetchMemoryTransport(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {decl}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	const fixture = "https://fixture.invalid/img"
	got, err := fetchVerifiedPublicImage(context.Background(), fixture, len(raw))
	if err != nil || got.MimeType != "image/png" || !bytes.Equal(got.Raw, raw) {
		t.Fatal("verified fetch should retain the original file bytes")
	}
	raw, decl = []byte("PNG-BYTES-abc123"), "text/plain"
	dataURL, err := (*relayAttempt)(nil).downloadImageToBase64DataURL(context.Background(), fixture)
	if err != nil || dataURL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(raw) {
		t.Fatal("output bridge must retain its legacy MIME fallback and bytes")
	}
	if _, err := fetchVerifiedPublicImage(context.Background(), fixture, len(raw)); err == nil {
		t.Fatal("input path must reject the same unverified bytes")
	}
}
