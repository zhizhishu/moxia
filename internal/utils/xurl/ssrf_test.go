package xurl

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func TestAdminOutboundAddressClasses(t *testing.T) {
	for _, value := range []string{
		"169.254.40.20", "fe80::10", "100.100.100.200", "fd00:ec2::254",
		"0.0.0.0", "0.3.4.5", "::", "255.255.255.255", "224.1.2.3", "ff02::1",
		"::ffff:169.254.40.20", "fe80::10%fixture",
	} {
		ip := netip.MustParseAddr(value)
		if !isBlockedAdminOutboundIP(ip, false) || !isBlockedAdminOutboundIP(ip, true) {
			t.Errorf("expected reserved class denial: %s", ip)
		}
	}
	for _, value := range []string{
		"127.0.0.2", "::1", "10.10.0.101", "172.16.0.9", "192.168.1.1", "100.64.0.9",
		"fd12::9", "fc00::8", "198.19.0.9", "::ffff:10.10.0.101",
	} {
		ip := netip.MustParseAddr(value)
		if isBlockedAdminOutboundIP(ip, false) || !isBlockedAdminOutboundIP(ip, true) {
			t.Errorf("expected private class to require strict mode: %s", ip)
		}
	}
	for _, ip := range []netip.Addr{netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("2001:db8::9")} {
		if isBlockedAdminOutboundIP(ip, false) || isBlockedAdminOutboundIP(ip, true) {
			t.Errorf("unexpected denial: %s", ip)
		}
	}
}

func TestAdminOutboundPolicyFlag(t *testing.T) {
	for _, value := range []string{"1", "TRUE", " Yes ", "on"} {
		t.Setenv(OutboundBlockPrivateNetEnv, value)
		if !BlockPrivateOutboundEnabled() {
			t.Errorf("flag %q did not enable", value)
		}
	}
	for _, value := range []string{"", "0", "false", "off", "other"} {
		t.Setenv(OutboundBlockPrivateNetEnv, value)
		if BlockPrivateOutboundEnabled() {
			t.Errorf("flag %q unexpectedly enabled", value)
		}
	}
}

func TestAdminURLPolicyOffline(t *testing.T) {
	t.Setenv(OutboundBlockPrivateNetEnv, "")
	for _, value := range []string{
		"", "https:///empty", "ftp://fixture.example/file", "socks5://fixture.example:1080",
		"https://fixture-user@model.example/catalog",
	} {
		if !errors.Is(ValidateAdminOutboundURL(value), ErrBlockedOutboundTarget) {
			t.Errorf("accepted invalid destination class %q", value)
		}
	}
	for _, host := range []string{"Metadata.Google.Internal.", "METADATA.GOOG", "metadata", "metadata.azure.com",
		"instance-data", "instance-data.ec2.internal"} {
		if !errors.Is(ValidateAdminOutboundURL("https://"+host), ErrBlockedOutboundTarget) ||
			!errors.Is(ValidateAdminProxyURL("http://"+host), ErrBlockedOutboundTarget) {
			t.Errorf("reserved host not denied: %s", host)
		}
	}
	for _, value := range []string{"http://cli-proxy-api:8317", "http://10.10.0.101:3100", "http://127.0.0.1"} {
		if err := ValidateAdminOutboundURL(value); err != nil {
			t.Errorf("default internal compatibility: %s: %v", value, err)
		}
	}
	for _, scheme := range []string{"http", "https", "socks", "socks5"} {
		if err := ValidateAdminProxyURL(scheme + "://fixture-user@proxy.example:1080"); err != nil {
			t.Errorf("proxy scheme %s: %v", scheme, err)
		}
	}
	if !errors.Is(ValidateAdminProxyURL("ftp://proxy.example"), ErrBlockedOutboundTarget) {
		t.Fatal("invalid proxy scheme was not rejected")
	}
	t.Setenv(OutboundBlockPrivateNetEnv, "true")
	for _, host := range []string{"LOCALHOST.", "service.Localhost", "[::1]", "10.0.0.1"} {
		if !errors.Is(ValidateAdminOutboundURL("http://"+host), ErrBlockedOutboundTarget) {
			t.Errorf("strict internal class not denied: %s", host)
		}
	}
}

func TestAdminSocketPolicyUsesNumericCandidate(t *testing.T) {
	t.Setenv(OutboundBlockPrivateNetEnv, "")
	if err := AdminOutboundDialControl("tcp4", "192.0.2.19:443", nil); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"fixture.example:443", "[fe80::8]:443", "missing-port"} {
		if !errors.Is(AdminOutboundDialControl("tcp", addr, nil), ErrBlockedOutboundTarget) {
			t.Errorf("invalid socket class accepted: %s", addr)
		}
	}
	t.Setenv(OutboundBlockPrivateNetEnv, "yes")
	if !errors.Is(AdminOutboundDialControl("tcp6", "[::1]:443", nil), ErrBlockedOutboundTarget) {
		t.Fatal("strict loopback class accepted")
	}
}

func TestAdminProbeRedirectPolicy(t *testing.T) {
	t.Setenv(OutboundBlockPrivateNetEnv, "")
	request := func(raw string) *http.Request {
		t.Helper()
		r, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := request("https://a.example/")
	for _, tc := range []struct {
		name   string
		url    string
		chain  []*http.Request
		denied bool
		strip  bool
	}{
		{"same", "https://A.example/next", []*http.Request{first}, false, false},
		{"host", "https://b.example/", []*http.Request{first}, false, true},
		{"port", "https://a.example:8080/", []*http.Request{first}, false, true},
		{"upgrade", "https://a.example/", []*http.Request{request("http://a.example/")}, false, true},
		{"return", "https://a.example/", []*http.Request{first, request("https://b.example/")}, false, true},
		{"downgrade", "http://a.example/", []*http.Request{first}, true, false},
		{"policy", "ftp://a.example/", []*http.Request{first}, true, false},
		{"fifth", "https://a.example/", []*http.Request{first, first, first, first, first}, false, false},
		{"sixth", "https://a.example/", []*http.Request{first, first, first, first, first, first}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.url)
			keys := []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie", "X-Channel-Custom", "Referer"}
			for _, k := range keys {
				r.Header.Set(k, "fixture")
			}
			err := SafeAdminProbeCheckRedirect(r, tc.chain)
			if tc.denied {
				if !errors.Is(err, ErrBlockedOutboundTarget) {
					t.Fatalf("expected policy error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				if (r.Header.Get(k) == "") != tc.strip {
					t.Errorf("unexpected header retention: %s", k)
				}
			}
		})
	}
}

type adminFixtureRoundTripper func(*http.Request) (*http.Response, error)

func (rt adminFixtureRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt(req)
}

func TestAdminClientPolicyWithoutNetwork(t *testing.T) {
	t.Setenv(OutboundBlockPrivateNetEnv, "on")
	for _, proxyURL := range []string{"", "http://proxy.example:3128", "https://proxy.example:8443",
		"socks://proxy.example:1080", "socks5://proxy.example:1080"} {
		t.Run(proxyURL, func(t *testing.T) {
			client, err := NewAdminProbeHTTPClient(proxyURL)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			tr := client.Transport.(*adminProbeTransport)
			inner := tr.next.(*http.Transport)
			if inner.DialContext == nil || client.CheckRedirect == nil || (proxyURL == "" && inner.Proxy != nil) {
				t.Fatal("missing guarded client configuration")
			}
			// Replace the network transport completely; even a regressed guard cannot dial.
			hits := 0
			tr.next = adminFixtureRoundTripper(func(r *http.Request) (*http.Response, error) {
				hits++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			})
			for _, host := range []string{"fixture.example", "192.0.2.19"} {
				before := hits
				r, err := http.NewRequest(http.MethodHead, "https://"+host, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(r)
				if proxyURL != "" && host == "fixture.example" {
					if !errors.Is(err, ErrBlockedOutboundTarget) || hits != before {
						t.Fatalf("unknown remote DNS result did not fail closed: %v", err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if hits != before+1 {
					t.Fatal("expected exactly one fixture call")
				}
			}
		})
	}
}
