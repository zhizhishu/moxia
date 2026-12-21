package xurl

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/proxy"
)

const OutboundBlockPrivateNetEnv = "MOXIA_OUTBOUND_BLOCK_PRIVATE_NET"

var ErrBlockedOutboundTarget = errors.New("outbound target address is blocked by security policy")

func BlockPrivateOutboundEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(OutboundBlockPrivateNetEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

var adminAlwaysBlocked = [...]netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("255.255.255.255/32"),
}

var adminStrictBlocked = [...]netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
}

func isBlockedAdminOutboundIP(ip netip.Addr, strict bool) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, prefix := range adminAlwaysBlocked {
		if prefix.Contains(ip) {
			return true
		}
	}
	if strict {
		if ip.IsLoopback() || ip.IsPrivate() {
			return true
		}
		for _, prefix := range adminStrictBlocked {
			if prefix.Contains(ip) {
				return true
			}
		}
	}
	return false
}

func ValidateAdminOutboundURL(rawURL string) error {
	return validateAdminURL(rawURL, false)
}

func ValidateAdminProxyURL(rawProxyURL string) error {
	return validateAdminURL(rawProxyURL, true)
}

func validateAdminURL(raw string, isProxy bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (!isProxy && u.User != nil) {
		return ErrBlockedOutboundTarget
	}
	switch u.Scheme {
	case "http", "https":
	case "socks", "socks5":
		if !isProxy {
			return ErrBlockedOutboundTarget
		}
	default:
		return ErrBlockedOutboundTarget
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	strict := BlockPrivateOutboundEnabled()
	if ip, err := netip.ParseAddr(host); err == nil {
		if isBlockedAdminOutboundIP(ip, strict) {
			return ErrBlockedOutboundTarget
		}
		return nil
	}
	host, err = idna.Lookup.ToASCII(host)
	if err != nil || host == "" {
		return ErrBlockedOutboundTarget
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	switch host {
	case "", "metadata.google.internal", "metadata.goog", "metadata", "metadata.azure.com",
		"instance-data", "instance-data.ec2.internal":
		return ErrBlockedOutboundTarget
	}
	if ip, err := netip.ParseAddr(host); err == nil && isBlockedAdminOutboundIP(ip, strict) {
		return ErrBlockedOutboundTarget
	}
	if strict && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return ErrBlockedOutboundTarget
	}
	return nil
}

// Control runs after local DNS resolution, on each actual socket candidate.
func AdminOutboundDialControl(network, address string, c syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return ErrBlockedOutboundTarget
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlockedOutboundTarget
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || isBlockedAdminOutboundIP(ip, BlockPrivateOutboundEnabled()) {
		return ErrBlockedOutboundTarget
	}
	return nil
}

func SafeAdminProbeCheckRedirect(req *http.Request, via []*http.Request) error {
	if req == nil || req.URL == nil || len(via) > 5 {
		return ErrBlockedOutboundTarget
	}
	if err := ValidateAdminOutboundURL(req.URL.String()); err != nil {
		return err
	}
	for _, prev := range via {
		if prev == nil || prev.URL == nil {
			return ErrBlockedOutboundTarget
		}
		if prev.URL.Scheme == "https" && req.URL.Scheme == "http" {
			return ErrBlockedOutboundTarget
		}
		if !strings.EqualFold(req.URL.Host, prev.URL.Host) || req.URL.Scheme != prev.URL.Scheme {
			// The channel may use arbitrary credential header names. Never forward
			// its initial headers (or a Referer bearing a query) past an origin change.
			clear(req.Header)
		}
	}
	return nil
}

type adminProbeTransport struct {
	next      http.RoundTripper
	remoteDNS bool
}

func (tr *adminProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || (req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host)) {
		return nil, ErrBlockedOutboundTarget
	}
	if err := ValidateAdminOutboundURL(req.URL.String()); err != nil {
		return nil, err
	}
	// A forward proxy resolves the origin itself. Its socket is checked locally,
	// not its DNS result. Strict mode requires an approved literal destination.
	if tr.remoteDNS && BlockPrivateOutboundEnabled() {
		if _, err := netip.ParseAddr(req.URL.Hostname()); err != nil {
			return nil, ErrBlockedOutboundTarget
		}
	}
	return tr.next.RoundTrip(req)
}

func (tr *adminProbeTransport) CloseIdleConnections() {
	if c, ok := tr.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func NewAdminProbeHTTPClient(rawProxyURL string) (*http.Client, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		return nil, errors.New("admin probe transport unavailable")
	}
	tr := base.Clone()
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 15 * time.Second, Control: AdminOutboundDialControl}
	tr.DialContext = dialer.DialContext
	tr.DialTLS, tr.DialTLSContext, tr.Proxy = nil, nil, nil

	if rawProxyURL != "" {
		if err := ValidateAdminProxyURL(rawProxyURL); err != nil {
			return nil, err
		}
		u, _ := url.Parse(rawProxyURL) // validated above
		switch u.Scheme {
		case "http", "https":
			tr.Proxy = http.ProxyURL(u)
		case "socks", "socks5":
			u.Scheme = "socks5"
			p, err := proxy.FromURL(u, dialer)
			if err != nil {
				return nil, errors.New("invalid SOCKS proxy configuration")
			}
			d, ok := p.(proxy.ContextDialer)
			if !ok {
				return nil, errors.New("SOCKS proxy does not support request cancellation")
			}
			tr.DialContext = d.DialContext
		}
	}
	return &http.Client{
		Transport:     &adminProbeTransport{next: tr, remoteDNS: rawProxyURL != ""},
		CheckRedirect: SafeAdminProbeCheckRedirect,
	}, nil
}
