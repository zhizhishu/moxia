package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/imageprobe"
)

const (
	maxDownloadedImageBytes = 32 << 20
	imagePrepTotalTimeout   = 45 * time.Second
	imageFetchSingleTimeout = 30 * time.Second
)

var (
	errImageDownloadTooLarge       = errors.New("image download exceeds 32 MiB")
	errImageDestination            = errors.New("image download destination is not public")
	allowPrivateImageDownloadHosts = false // Existing test-only hook; never configured in production.
)

type fetchedImageBytes struct {
	Raw      []byte
	MimeType string
}

var nonPublicImageNets = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var imageIPv6Unicast = netip.MustParsePrefix("2000::/3")

func isPublicImageAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !imageIPv6Unicast.Contains(ip)) {
		return false
	}
	for _, p := range nonPublicImageNets {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func validatePublicImageURL(u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return errors.New("invalid image download URL")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !allowPrivateImageDownloadHosts && !isPublicImageAddr(ip) {
		return errImageDestination
	}
	return nil
}

func imageDownloadControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	ip, parseErr := netip.ParseAddr(host)
	if err != nil || parseErr != nil || (!allowPrivateImageDownloadHosts && !isPublicImageAddr(ip)) {
		return errImageDestination
	}
	return nil
}

func checkImageRedirect(req *http.Request, via []*http.Request) error {
	if err := validatePublicImageURL(req.URL); err != nil {
		return err
	}
	if len(via) > 5 || (len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http") {
		return errors.New("image download redirect refused")
	}
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	req.Header.Del("Referer")
	return nil
}

// A dedicated transport: no channel headers, cookie jar, or environment proxy. Check
// the resolved address at socket creation, not just the hostname before resolution.
var imageDownloadClient = &http.Client{
	CheckRedirect: checkImageRedirect,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second, KeepAlive: 10 * time.Second, Control: imageDownloadControl,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	},
}

func fetchPublicURLBytesBounded(ctx context.Context, rawURL string, maxBytes int) ([]byte, string, error) {
	if maxBytes <= 0 {
		return nil, "", errImageDownloadTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, imageFetchSingleTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", errors.New("invalid image download URL")
	}
	req.Header.Set("User-Agent", dbmodel.DefaultGenericUA)
	if err := validatePublicImageURL(req.URL); err != nil {
		return nil, "", err
	}
	resp, err := imageDownloadClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		// A url.Error includes the original signed URL even when the dial error does not.
		return nil, "", errors.New("image download request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("image download returned HTTP %d", resp.StatusCode)
	}
	limit := min(maxBytes, maxDownloadedImageBytes)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if len(raw) > limit {
		return nil, "", errImageDownloadTooLarge
	}
	if err != nil || len(raw) == 0 {
		return nil, "", errors.New("image download returned an empty or unreadable body")
	}
	return raw, resp.Header.Get("Content-Type"), nil
}

func sniffVerifiedRasterMime(raw []byte, declaredContentType string) (string, error) {
	var mime string
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		mime = "image/png"
	case bytes.HasPrefix(raw, []byte("\xff\xd8\xff")):
		mime = "image/jpeg"
	case len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		mime = "image/webp"
	case bytes.HasPrefix(raw, []byte("GIF87a")), bytes.HasPrefix(raw, []byte("GIF89a")):
		mime = "image/gif"
	}
	if mime == "" || imageprobe.PixelArea(raw) <= 0 {
		return "", errors.New("image download is not a recognized raster image")
	}
	declared, _, _ := strings.Cut(declaredContentType, ";")
	switch strings.ToLower(strings.TrimSpace(declared)) {
	case "", "application/octet-stream", "binary/octet-stream", mime:
		return mime, nil
	case "image/jpg":
		if mime == "image/jpeg" {
			return mime, nil
		}
	}
	return "", errors.New("image download content type does not match the image")
}

func fetchVerifiedPublicImage(ctx context.Context, rawURL string, maxBytes int) (fetchedImageBytes, error) {
	raw, declared, err := fetchPublicURLBytesBounded(ctx, rawURL, maxBytes)
	if err != nil {
		return fetchedImageBytes{}, err
	}
	mime, err := sniffVerifiedRasterMime(raw, declared)
	if err != nil {
		return fetchedImageBytes{}, err
	}
	return fetchedImageBytes{Raw: raw, MimeType: mime}, nil
}
