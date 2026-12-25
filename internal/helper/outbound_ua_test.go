package helper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func assertUnifiedHelperUA(t *testing.T, label, ua string) {
	t.Helper()
	if ua != model.DefaultGenericUA {
		t.Fatalf("%s user-agent = %q, want %q", label, ua, model.DefaultGenericUA)
	}
	for _, forbidden := range []string{"moxia", "Moxia", "octopus", "Go-http-client"} {
		if strings.Contains(ua, forbidden) {
			t.Fatalf("%s user-agent %q leaks %q", label, ua, forbidden)
		}
	}
}

func TestCheckChannelProxyConnectivityUsesUnifiedUserAgent(t *testing.T) {
	var (
		mu    sync.Mutex
		gotUA string
	)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotUA = r.Header.Get("User-Agent")
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()

	proxyURL := proxy.URL
	channel := &model.Channel{
		Proxy:        true,
		ChannelProxy: &proxyURL,
		BaseUrls:     []model.BaseUrl{{URL: "http://upstream.example.test"}},
	}
	if _, status, err := CheckChannelProxyConnectivity(context.Background(), channel); err != nil {
		t.Fatalf("CheckChannelProxyConnectivity: %v", err)
	} else if status != http.StatusNoContent {
		t.Fatalf("probe status = %d, want %d", status, http.StatusNoContent)
	}
	mu.Lock()
	ua := gotUA
	mu.Unlock()
	assertUnifiedHelperUA(t, "proxy probe", ua)
}

func TestGetUrlDelayUsesUnifiedUserAgent(t *testing.T) {
	var (
		mu    sync.Mutex
		gotUA string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotUA = r.Header.Get("User-Agent")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if _, err := GetUrlDelay(server.Client(), server.URL, context.Background()); err != nil {
		t.Fatalf("GetUrlDelay: %v", err)
	}
	mu.Lock()
	ua := gotUA
	mu.Unlock()
	assertUnifiedHelperUA(t, "delay probe", ua)
}
