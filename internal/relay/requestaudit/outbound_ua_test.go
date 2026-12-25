package requestaudit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func assertAuditUnifiedUA(t *testing.T, label, ua string) {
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

func TestDecisionsCallerUsesUnifiedUserAgent(t *testing.T) {
	uaCh := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uaCh <- r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":[{"name":"q1","probability":1}]}`))
	}))
	defer server.Close()
	resolve := func(_ context.Context, _ int, _ int64, fn func(string, string, *http.Client, AdmitAuditCall) (int, error)) error {
		_, err := fn(server.URL, "sk-audit-test", nil, func(context.Context) (func(), error) {
			return func() {}, nil
		})
		return err
	}
	_, called, err := NewChannelDecisionsCaller(resolve)(context.Background(),
		SampleContext{ChannelID: 68, Model: "gpt-6-luna", Sample: []byte("fixture sample payload")},
		[]Question{{RuleID: "q1", Query: "Is the payload safe?"}})
	if err != nil || !called {
		t.Fatalf("decisions caller: err=%v called=%v", err, called)
	}
	assertAuditUnifiedUA(t, "decisions", <-uaCh)
}

func TestModerationCallerUsesUnifiedUserAgent(t *testing.T) {
	uaCh := make(chan string, 1)
	withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
		uaCh <- r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"flagged":false,"categories":{},"category_scores":{}}]}`))
	}, func(caller OpenAIModerationCaller) {
		_, called, err := caller(context.Background(), 70, "omni-moderation-latest", moderationTextInput("hello world"))
		if err != nil || !called {
			t.Fatalf("moderation caller: err=%v called=%v", err, called)
		}
		assertAuditUnifiedUA(t, "moderation", <-uaCh)
	})
}
