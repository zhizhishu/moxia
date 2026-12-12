package relay

// Relay wiring for the admin custom rules (manual words + regex patterns, the `M`
// detector): the rules must reach the engine for a channel whose flags include M,
// must be ignored for a channel whose flags do not, and a stored config the
// parser rejects must fail the request closed instead of forwarding the original
// text unscanned.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const (
	// redactCustomTestRules holds one manual word and one enabled regex rule; both
	// values below are obviously-fake fixtures for the isolated temp DB.
	redactCustomTestRules = `{"manual_words":["acme-internal-host"],` +
		`"regex_rules":[{"id":"acme-sku","name":"ACME SKU","pattern":"ACME-[0-9]{4,}","enabled":true}]}`
	redactCustomTestManualWord = "acme-internal-host"
	redactCustomTestRegexValue = "ACME-77123"
	// redactCustomTestInvalidRules is rejected by model.ParseRedactCustomRules (a
	// one-character manual word). Only a raw settings write can store it, which is
	// the upgrade/import case this fail-closed path exists for.
	redactCustomTestInvalidRules = `{"manual_words":["x"]}`
)

func seedRedactCustomRules(t *testing.T, raw string) {
	t.Helper()
	if err := op.SettingSetString(dbmodel.SettingKeyRedactCustomRules, raw); err != nil {
		t.Fatalf("seed custom rules: %v", err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRedactCustomRules, "") })
}

// TestRelayRedactCustomRulesRoundTrip: with flags "M" the stored manual word and
// regex rule both reach the upstream as placeholders and both come back restored
// to the client. "M" alone is used so neither hit can come from a built-in
// detector.
func TestRelayRedactCustomRulesRoundTrip(t *testing.T) {
	setupRedactDB(t)
	seedRedactCustomRules(t, redactCustomTestRules)

	var mu sync.Mutex
	var upstreamBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		body := string(buf[:n])
		mu.Lock()
		upstreamBody = body
		mu.Unlock()
		// Echo EVERY placeholder back inside the reply.
		tokens := redactTokenRe.FindAllString(body, -1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-custom","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"seen ` +
			strings.Join(tokens, " and ") + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":3,"total_tokens":6}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-custom-m", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "M", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"request-model","messages":[{"role":"user","content":"host ` + redactCustomTestManualWord +
		` owns sku ` + redactCustomTestRegexValue + `"}]}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	engine.ServeHTTP(rec, c.Request)

	mu.Lock()
	sent := upstreamBody
	mu.Unlock()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s\noutbound body: %s", rec.Code, rec.Body.String(), sent)
	}
	if strings.Contains(sent, redactCustomTestManualWord) {
		t.Fatalf("manual word reached the upstream: %s", sent)
	}
	if strings.Contains(sent, redactCustomTestRegexValue) {
		t.Fatalf("regex-rule match reached the upstream: %s", sent)
	}
	if got := len(redactTokenRe.FindAllString(sent, -1)); got != 2 {
		t.Fatalf("expected two placeholders in the upstream body, got %d: %s", got, sent)
	}
	if !strings.Contains(rec.Body.String(), redactCustomTestManualWord) {
		t.Fatalf("client did not see the manual word restored: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), redactCustomTestRegexValue) {
		t.Fatalf("client did not see the regex match restored: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "{{Redact:") {
		t.Fatalf("a placeholder leaked to the client: %s", rec.Body.String())
	}
}

// TestRelayRedactCustomRulesIgnoredWithoutMFlag: the same stored rules must not
// apply when the channel flags leave M out. The channel still redacts (flags "E"),
// so this pins "M gates the admin rules", not "redaction is off".
func TestRelayRedactCustomRulesIgnoredWithoutMFlag(t *testing.T) {
	setupRedactDB(t)
	seedRedactCustomRules(t, redactCustomTestRules)

	var mu sync.Mutex
	var upstreamBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 1<<20)
		n, _ := r.Body.Read(buf)
		mu.Lock()
		upstreamBody = string(buf[:n])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-nom","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-custom-no-m", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "E", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"request-model","messages":[{"role":"user","content":"host ` + redactCustomTestManualWord +
		` owns sku ` + redactCustomTestRegexValue + `"}]}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	engine.ServeHTTP(rec, c.Request)

	mu.Lock()
	sent := upstreamBody
	mu.Unlock()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s\noutbound body: %s", rec.Code, rec.Body.String(), sent)
	}
	if !strings.Contains(sent, redactCustomTestManualWord) {
		t.Fatalf("without M the manual word must be left alone, got: %s", sent)
	}
	if !strings.Contains(sent, redactCustomTestRegexValue) {
		t.Fatalf("without M the regex-rule match must be left alone, got: %s", sent)
	}
	if tokens := redactTokenRe.FindAllString(sent, -1); len(tokens) > 0 {
		t.Fatalf("without M nothing may be redacted, got tokens %v in: %s", tokens, sent)
	}
}

// TestRelayRedactCustomRulesInvalidConfigFailsClosed: a stored config the parser
// rejects must reject the request with M enabled — nothing may be forwarded, and
// the client must not get a success it was never protected for.
func TestRelayRedactCustomRulesInvalidConfigFailsClosed(t *testing.T) {
	setupRedactDB(t)
	seedRedactCustomRules(t, redactCustomTestInvalidRules)

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"chatcmpl-x","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(upstream.Close)
	newRedactChannelFull(t, "redact-custom-invalid", upstream.URL, outbound.OutboundTypeOpenAIChat, true, "M", 1)

	engine := newRedactGinEngine()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"host `+redactCustomTestManualWord+`"}]}`))
	engine.ServeHTTP(rec, c.Request)

	if rec.Code == http.StatusOK {
		t.Fatalf("an invalid stored custom-rules config must not succeed: %d %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("nothing may be forwarded upstream, hits=%d", got)
	}
}

// TestRedactFlagsEnableManual pins the flag gate the loader uses, including the
// "empty string = all detectors" rule that keeps existing channels covering M and
// the old "HPSIBEG" value meaning M off.
func TestRedactFlagsEnableManual(t *testing.T) {
	cases := []struct {
		flags string
		want  bool
	}{
		{flags: "", want: true},
		{flags: "   ", want: true},
		{flags: "M", want: true},
		{flags: "m", want: true},
		{flags: "HPSIBEGM", want: true},
		{flags: "EM", want: true},
		{flags: "HPSIBEG", want: false},
		{flags: "E", want: false},
	}
	for _, tc := range cases {
		if got := redactFlagsEnableManual(tc.flags); got != tc.want {
			t.Fatalf("redactFlagsEnableManual(%q) = %v, want %v", tc.flags, got, tc.want)
		}
	}
}

// TestLoadRedactCustomRulesCachesByRawValue pins the single-entry cache: the same
// raw value is parsed once, a CHANGED value is re-parsed (an admin save takes
// effect without a restart), and a rejected value is never cached as success.
func TestLoadRedactCustomRulesCachesByRawValue(t *testing.T) {
	setupRedactDB(t)
	seedRedactCustomRules(t, redactCustomTestRules)

	first, err := loadRedactCustomRules()
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	second, err := loadRedactCustomRules()
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if len(first.ManualWords) != 1 || len(second.ManualWords) != 1 || first.ManualWords[0] != second.ManualWords[0] {
		t.Fatalf("cached load differs from the first load: %#v vs %#v", first, second)
	}

	seedRedactCustomRules(t, `{"manual_words":["falcon-host"]}`)
	changed, err := loadRedactCustomRules()
	if err != nil {
		t.Fatalf("changed load: %v", err)
	}
	if len(changed.ManualWords) != 1 || changed.ManualWords[0] != "falcon-host" {
		t.Fatalf("a changed setting must be re-parsed, got %#v", changed.ManualWords)
	}

	seedRedactCustomRules(t, redactCustomTestInvalidRules)
	if _, err := loadRedactCustomRules(); err == nil {
		t.Fatal("an invalid value must be reported, not cached as success")
	}
	var configErr *RedactCustomRulesConfigError
	if _, err := loadRedactCustomRules(); !errors.As(err, &configErr) {
		t.Fatalf("the second load must fail the same way, got %v", err)
	}

	// Back to a valid value: the failure must not have poisoned the cache.
	seedRedactCustomRules(t, redactCustomTestRules)
	if _, err := loadRedactCustomRules(); err != nil {
		t.Fatalf("a valid value after a rejected one must load: %v", err)
	}
}
