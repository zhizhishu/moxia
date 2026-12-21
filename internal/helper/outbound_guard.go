package helper

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// resolveChannelProxyURL locates the raw proxy URL and its config source
// without validating outbound policy, so metadata callers still get redacted
// scheme/host diagnostics even when a proxy scheme or target is rejected.
func resolveChannelProxyURL(channel *model.Channel) (raw, source string, err error) {
	if channel == nil {
		return "", "", errors.New("channel is nil")
	}
	if !channel.Proxy {
		return "", "", nil
	}
	if channel.ChannelProxy != nil {
		raw = strings.TrimSpace(*channel.ChannelProxy)
	}
	if raw != "" {
		return raw, "channel", nil
	}
	source = "system"
	raw, err = op.SettingGetString(model.SettingKeyProxyURL)
	if err != nil {
		return "", source, err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", source, errors.New("proxy url is empty")
	}
	return raw, source, nil
}

// A proxy-enabled probe must not silently switch to a direct connection.
func adminProbeProxyURL(channel *model.Channel) (raw, source string, err error) {
	raw, source, err = resolveChannelProxyURL(channel)
	if err != nil || raw == "" {
		return raw, source, err
	}
	if err := xurl.ValidateAdminProxyURL(raw); err != nil {
		return raw, source, err
	}
	return raw, source, nil
}

func adminProbeHTTPClient(channel *model.Channel) (*http.Client, error) {
	raw, _, err := adminProbeProxyURL(channel)
	if err != nil {
		return nil, err
	}
	return xurl.NewAdminProbeHTTPClient(raw)
}

// Latency probes inherit a transport whose DNS/dial path is not controlled here.
// Under strict policy accept only already-classified literals, including redirects.
func validateDelayDestination(req *http.Request) error {
	if xurl.BlockPrivateOutboundEnabled() {
		if _, err := netip.ParseAddr(req.URL.Hostname()); err != nil {
			return xurl.ErrBlockedOutboundTarget
		}
	}
	return nil
}

func guardedDelayClient(original *http.Client) (*http.Client, error) {
	if original == nil {
		return nil, errors.New("missing latency probe transport")
	}
	// Do not mutate a shared client or propagate its cookie jar to a new origin.
	client := &http.Client{Transport: original.Transport, Timeout: original.Timeout}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if original.CheckRedirect != nil {
			if err := original.CheckRedirect(req, via); err != nil {
				return err
			}
		}
		if err := xurl.SafeAdminProbeCheckRedirect(req, via); err != nil {
			return err
		}
		return validateDelayDestination(req)
	}
	return client, nil
}
