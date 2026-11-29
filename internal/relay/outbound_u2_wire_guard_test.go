package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestU2GuardSendPreservesTLSFaceThroughChannelProxy(t *testing.T) {
	type helloProfile struct {
		ciphers []uint16
		alpn    []string
		curves  []tls.CurveID
	}
	hellos := make(chan helloProfile, 4)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("fake upstream should abort at ClientHello")
	}))
	upstream.TLS = &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			hellos <- helloProfile{slices.Clone(hello.CipherSuites), slices.Clone(hello.SupportedProtos), slices.Clone(hello.SupportedCurves)}
			return nil, errors.New("end guard test after capturing ClientHello")
		},
	}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)

	authorities := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := upstream.Listener.Addr().String()
		if r.Method != http.MethodConnect || r.Host != target {
			t.Errorf("proxy got %s %s, want CONNECT %s", r.Method, r.Host, target)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		authorities <- r.Host
		to, err := net.DialTimeout("tcp", target, 2*time.Second)
		if err != nil {
			t.Errorf("dial fake upstream: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer to.Close()
		from, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack fake proxy: %v", err)
			return
		}
		defer from.Close()
		if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Errorf("write CONNECT response: %v", err)
			return
		}
		if err := rw.Flush(); err != nil {
			t.Errorf("flush CONNECT response: %v", err)
			return
		}
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(to, rw)
			close(done)
		}()
		_, _ = io.Copy(from, to)
		_ = from.Close()
		<-done
	}))
	t.Cleanup(proxy.Close)

	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeCustomOpenAIChat,
		Cloak: dbmodel.ChannelCloak{Shape: "codex"},
	}
	attempt := &relayAttempt{channel: channel, relayRequest: &relayRequest{internalRequest: chatInternalRequest()}}
	send := func() helloProfile {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		// Keep the target path neutral so the transport cannot infer Codex from it.
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstream.URL+"/custom/submit", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := attempt.sendRequest(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			t.Fatal("fake upstream deliberately aborts the handshake")
		}
		select {
		case hello := <-hellos:
			return hello
		default:
			t.Fatalf("no ClientHello reached the expected fake TLS upstream: %v", err)
			return helloProfile{}
		}
	}
	direct := send()
	wantAlternates := []string{"h2", "http/1.1"}
	wantCipherPrefix := []uint16{tls.TLS_AES_256_GCM_SHA384, tls.TLS_AES_128_GCM_SHA256, tls.TLS_CHACHA20_POLY1305_SHA256}
	if !slices.Equal(direct.alpn, wantAlternates) || len(direct.ciphers) < len(wantCipherPrefix) ||
		!slices.Equal(direct.ciphers[:len(wantCipherPrefix)], wantCipherPrefix) ||
		!slices.Equal(direct.curves, []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}) {
		t.Fatalf("direct outbound ClientHello does not carry the Codex profile: %+v", direct)
	}
	proxyURL := proxy.URL
	channel.Proxy = true
	channel.ChannelProxy = &proxyURL
	if tunneled := send(); !reflect.DeepEqual(tunneled, direct) {
		t.Fatalf("proxy changed ClientHello profile: direct=%+v via CONNECT=%+v", direct, tunneled)
	}
	select {
	case authority := <-authorities:
		if authority != upstream.Listener.Addr().String() {
			t.Fatalf("unexpected proxy target: %q", authority)
		}
	default:
		t.Fatal("shaped request bypassed the configured proxy")
	}
}

func TestU2GuardProductionAndRaceWireAndAccounting(t *testing.T) {
	ctx := setupRelayKeyRetryDB(t)
	balancer.ResetChannelGates()
	t.Cleanup(balancer.ResetChannelGates)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetInt(dbmodel.SettingKeyUpstreamRequestBodyLog, 1); err != nil {
		t.Fatal(err)
	}

	const (
		route       = "u2-guard/wire"
		modelName   = "gpt-5.2-chat"
		endpoint    = "/edge/chat%2Fcompletions?mode=guard&literal=a%2Bb"
		winnerKey   = "u2-guard-primary-test-key"
		loserKey    = "u2-guard-hedge-test-key"
		contentWait = 30 * time.Millisecond
	)
	var racing atomic.Bool
	var notifyLoser sync.Once
	loserArrived := make(chan struct{})
	shots := make(chan prodWireShot, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read fake upstream request: %v", err)
			return
		}
		select {
		case shots <- prodWireShot{method: r.Method, requestURI: r.RequestURI, header: r.Header.Clone(), body: body}:
		default:
			t.Error("too many requests at fake upstream")
			return
		}
		if r.Header.Get("Authorization") == "Bearer "+loserKey {
			notifyLoser.Do(func() { close(loserArrived) })
			// Let the winner cancel this real contender while it waits for headers.
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("winning contender did not cancel the hedge")
			}
			return
		}
		if racing.Load() {
			select {
			case <-loserArrived:
			case <-time.After(3 * time.Second):
				t.Error("race did not send the hedge")
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		time.Sleep(contentWait)
		_, _ = io.WriteString(w, `data: {"id":"u2-guard","object":"chat.completion.chunk","created":1,"model":"gpt-5.2-chat","choices":[{"index":0,"delta":{"role":"assistant","content":"guard answer"},"finish_reason":null}]}

data: {"id":"u2-guard","object":"chat.completion.chunk","created":1,"model":"gpt-5.2-chat","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18,"prompt_tokens_details":{"cached_tokens":3}}}

data: [DONE]

`)
	}))
	t.Cleanup(upstream.Close)

	override := `{"temperature":null,"max_tokens":42,"user":"channel-override"}`
	channel := dbmodel.Channel{
		Name: "u2-guard-wire", Type: outbound.OutboundTypeCustomOpenAIChat, Enabled: true, Priority: 1,
		Model: modelName, ModelMapping: map[string]string{route: modelName},
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL + endpoint}},
		Cloak:    dbmodel.ChannelCloak{Shape: "codex"}, ParamOverride: &override,
		CustomHeader: []dbmodel.CustomHeader{
			{HeaderKey: "User-Agent", HeaderValue: "discarded-custom-UA"},
			{HeaderKey: "Originator", HeaderValue: "discarded-custom-originator"},
			{HeaderKey: "X-U2-Guard", HeaderValue: "kept"},
		},
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: winnerKey, Remark: "u2-primary"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatal(err)
	}
	call := func() dbmodel.RelayLog {
		t.Helper()
		if err := op.RelayLogClear(ctx, nil); err != nil {
			t.Fatal(err)
		}
		before := op.StatsChannelGet(channel.ID)
		status, body := doProdWireRequest(prodWireCase{
			inboundType: inbound.InboundTypeOpenAIChat, inboundPath: "/v1/chat/completions",
			inboundBody: `{"model":"u2-guard/wire","stream":true,"temperature":0.4,"messages":[{"role":"user","content":"literal <tag> & query"}]}`,
		})
		if status != http.StatusOK || !strings.Contains(body, "guard answer") || !strings.Contains(body, "[DONE]") {
			t.Fatalf("downstream status=%d body=%s", status, body)
		}
		after := op.StatsChannelGet(channel.ID)
		// Channel accounting has a single exit (RelayMetrics.Save -> saveChannelStats ->
		// StatsChannelUpdate), so one successful attempt is exactly +1. Token usage is
		// contributed only by Save, on the final channel.
		if after.RequestSuccess-before.RequestSuccess != 1 || after.RequestFailed != before.RequestFailed ||
			after.InputToken-before.InputToken != 11 || after.OutputToken-before.OutputToken != 7 ||
			after.CacheHitToken-before.CacheHitToken != 3 {
			t.Fatalf("channel stats changed: before=%+v after=%+v", before.StatsMetrics, after.StatsMetrics)
		}
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
		if err != nil || len(logs) != 1 {
			t.Fatalf("expected a single request log, got %d: %v", len(logs), err)
		}
		entry, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if entry.ChannelId != channel.ID || entry.ChannelKeyRemark != "u2-primary" ||
			entry.ActualModelName != modelName || entry.InputTokens != 11 || entry.OutputTokens != 7 ||
			entry.CacheHitTokens != 3 || entry.TotalAttempts != 1 {
			t.Fatalf("winning channel, usage or attempts changed: channel=%d key=%q model=%q tokens=(%d,%d,%d) attempts=%d",
				entry.ChannelId, entry.ChannelKeyRemark, entry.ActualModelName, entry.InputTokens, entry.OutputTokens,
				entry.CacheHitTokens, entry.TotalAttempts)
		}
		if entry.Ftut < int(contentWait.Milliseconds()) || entry.UseTime < entry.Ftut {
			t.Fatalf("ftut=%d total=%d, want first content after %v and before settlement", entry.Ftut, entry.UseTime, contentWait)
		}
		return *entry
	}

	serialLog := call()
	if len(shots) != 1 || len(serialLog.Attempts) != 1 {
		t.Fatalf("serial upstream=%d audit=%d, want 1 each", len(shots), len(serialLog.Attempts))
	}
	serial := <-shots
	raceMode := true
	if _, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: channel.ID, RaceMode: &raceMode,
		KeysToAdd: []dbmodel.ChannelKeyAddRequest{{Enabled: true, ChannelKey: loserKey, Remark: "u2-hedge"}},
	}, ctx); err != nil {
		t.Fatal(err)
	}
	racing.Store(true)
	raceLog := call()
	if len(shots) != 2 || len(raceLog.Attempts) != 2 {
		t.Fatalf("race upstream=%d audit=%d, want 2 each", len(shots), len(raceLog.Attempts))
	}
	var winner, loser prodWireShot
	for i := 0; i < 2; i++ {
		shot := <-shots
		if shot.header.Get("Authorization") == "Bearer "+winnerKey {
			winner = shot
		} else {
			loser = shot
		}
	}
	if winner.method != http.MethodPost || winner.requestURI != endpoint || !reflect.DeepEqual(serial, winner) {
		t.Fatalf("serial and race winning wire differ: serial=%+v race=%+v", serial, winner)
	}
	if loser.header.Get("Authorization") != "Bearer "+loserKey {
		t.Fatalf("hedge did not use its selected key: %v", loser.header)
	}
	if originator, ua := winner.header.Get("Originator"), winner.header.Get("User-Agent"); originator == "" ||
		!strings.HasPrefix(ua, originator+"/") || strings.Contains(ua, "discarded") ||
		winner.header.Get("Accept-Encoding") != "" || winner.header.Get("X-U2-Guard") != "kept" ||
		winner.header.Get("X-Api-Key") != "" {
		t.Fatalf("unexpected Codex wire headers: %v", winner.header)
	}
	var payload map[string]any
	if err := json.Unmarshal(winner.body, &payload); err != nil {
		t.Fatal(err)
	}
	if _, present := payload["temperature"]; present || payload["model"] != modelName ||
		payload["max_tokens"] != float64(42) || payload["user"] != "channel-override" ||
		!bytes.Contains(winner.body, []byte("literal <tag> & query")) {
		t.Fatalf("mapped/overridden wire body changed: %s", winner.body)
	}
	if serialLog.UpstreamRequestBody != string(serial.body) || raceLog.UpstreamRequestBody != string(winner.body) ||
		raceLog.Cost != serialLog.Cost {
		t.Fatal("logged wire snapshot or cost differs between serial and winning racer")
	}
	serialAttempt := serialLog.Attempts[0]
	winnerAttempt := raceLog.Attempts[1]
	if serialAttempt.UpstreamPath != "/edge/chat%2Fcompletions" ||
		winnerAttempt.Status != dbmodel.AttemptSuccess ||
		winnerAttempt.ChannelKeyID != serialAttempt.ChannelKeyID ||
		winnerAttempt.UpstreamPath != serialAttempt.UpstreamPath ||
		raceLog.Attempts[0].Msg != dbmodel.AttemptMsgRacedOut {
		t.Fatalf("attempt attribution changed: serial=%+v race=%+v", serialLog.Attempts, raceLog.Attempts)
	}
}
