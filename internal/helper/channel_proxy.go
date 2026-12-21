package helper

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

const channelProxyProbeTimeout = 10 * time.Second

type ChannelProxyInfo struct {
	Used        bool
	Source      string
	Scheme      string
	Host        string
	Description string
}

// ChannelProxyInfoFor returns redacted proxy metadata that matches
// ChannelHttpClient's routing decision.
func ChannelProxyInfoFor(channel *model.Channel) (ChannelProxyInfo, error) {
	if channel == nil {
		return ChannelProxyInfo{}, fmt.Errorf("channel is nil")
	}
	if !channel.Proxy {
		return ChannelProxyInfo{Description: "direct"}, nil
	}

	raw, source, err := resolveChannelProxyURL(channel)
	if err != nil {
		return ChannelProxyInfo{Used: true, Source: source}, err
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ChannelProxyInfo{Used: true, Source: source}, fmt.Errorf("invalid proxy url")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	host := parsed.Host
	if scheme == "" {
		scheme = "proxy"
	}
	if host == "" {
		host = redactedURLForDisplay(raw)
	}
	description := fmt.Sprintf("%s %s proxy %s", source, scheme, host)
	return ChannelProxyInfo{
		Used:        true,
		Source:      source,
		Scheme:      scheme,
		Host:        host,
		Description: description,
	}, nil
}

// CheckChannelProxyConnectivity verifies that the configured HTTP/SOCKS proxy
// can establish a request to the channel base URL. Any HTTP status from the
// target counts as connectivity success; provider/API validity is tested by the
// subsequent model request.
func CheckChannelProxyConnectivity(ctx context.Context, channel *model.Channel) (ChannelProxyInfo, int, error) {
	if channel == nil {
		return ChannelProxyInfo{}, 0, fmt.Errorf("channel is nil")
	}
	target := strings.TrimSpace(channel.GetBaseUrl())
	if !channel.Proxy {
		if target != "" {
			if err := xurl.ValidateAdminOutboundURL(target); err != nil {
				return ChannelProxyInfo{}, 0, err
			}
		}
		return ChannelProxyInfo{}, 0, nil
	}

	info, err := ChannelProxyInfoFor(channel)
	if err != nil {
		return info, 0, err
	}
	if target != "" {
		if err := xurl.ValidateAdminOutboundURL(target); err != nil {
			return info, 0, err
		}
	}
	client, err := adminProbeHTTPClient(channel)
	if err != nil {
		return info, 0, err
	}

	defer client.CloseIdleConnections()
	if target == "" {
		return info, 0, fmt.Errorf("channel has no base url")
	}
	probeURL, err := normalizeProxyProbeURL(target)
	if err != nil {
		return info, 0, err
	}
	if err := xurl.ValidateAdminOutboundURL(probeURL); err != nil {
		return info, 0, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, channelProxyProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, probeURL, nil)
	if err != nil {
		return info, 0, err
	}
	req.Header.Set("User-Agent", "Moxia-Proxy-Check/1.0")
	info.Description = fmt.Sprintf("%s -> %s", info.Description, redactedURLForDisplay(probeURL))

	resp, err := client.Do(req)
	if err != nil {
		return info, 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return info, resp.StatusCode, nil
}

func normalizeProxyProbeURL(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid base url")
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid base url")
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String(), nil
}

func redactedURLForDisplay(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSpace(raw)
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String()
}
