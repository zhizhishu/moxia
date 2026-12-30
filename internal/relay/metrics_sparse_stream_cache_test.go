package relay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	openaiIn "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOut "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const (
	cacheStart = `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":7}}}`
	cacheStop  = `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	cacheTail  = `{"id":"c1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105}}`
)

func sparseCacheUsage(t *testing.T, in model.Inbound, events ...string) *model.Usage {
	t.Helper()
	ctx := context.Background()
	out := &openaiOut.ChatOutbound{}
	for _, event := range events {
		chunk, err := out.TransformStream(ctx, []byte(event))
		if err != nil || chunk == nil {
			t.Fatalf("chat stream: %v (%+v)", err, chunk)
		}
		if _, err = in.TransformStream(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := in.GetInternalResponse(ctx)
	if err != nil || resp == nil || resp.Usage == nil {
		t.Fatalf("%T aggregate: %v (%+v)", in, err, resp)
	}
	return resp.Usage
}

// Identical inbound inputs also reach committed failures (see below). Keep the
// original three-frame fixture and 7/100 requirement at the successful commit.
func TestSparseCacheUsageReproChat(t *testing.T) {
	m, _ := replaySparseCache(t, inbound.InboundTypeOpenAIChat, false, "", cacheStart, cacheStop, cacheTail)
	u := m.InternalResponse.Usage
	if hit, _, input := usageCacheStats(u); hit != 7 || input != 100 {
		t.Fatalf("Chat: got %d/%d, want 7/100", hit, input)
	}
}

func TestSparseCacheUsageReproResponses(t *testing.T) {
	m, _ := replaySparseCache(t, inbound.InboundTypeOpenAIResponse, false, "", cacheStart, cacheStop, cacheTail)
	u := m.InternalResponse.Usage
	if hit, _, input := usageCacheStats(u); hit != 7 || input != 100 {
		t.Fatalf("Responses: got %d/%d, want 7/100", hit, input)
	}
}

func TestSparseCacheStreamControls(t *testing.T) {
	for _, fresh := range []func() model.Inbound{
		func() model.Inbound { return &openaiIn.ChatInbound{} },
		func() model.Inbound { return &openaiIn.ResponseInbound{} },
	} {
		first := sparseCacheUsage(t, fresh(), cacheStart)
		if hit, _, input := usageCacheStats(first); hit != 7 || input != 100 || !first.CacheReadInputTokensPresent {
			t.Fatalf("first frame was not 7/100: %+v", first)
		}
		for _, n := range []int64{0, 3, 7} {
			tail := strings.Replace(cacheTail, `"total_tokens":105`, `"total_tokens":105,"prompt_tokens_details":{"cached_tokens":`+strconv.FormatInt(n, 10)+`}`, 1)
			u := sparseCacheUsage(t, fresh(), cacheStart, cacheStop, tail)
			if hit, write, input := usageCacheStats(u); hit != n || write != 0 || input != 100 || !u.PromptTokensDetails.CachedTokensExplicit() {
				t.Fatalf("explicit %d lost or summed: %d/%d, writes %d", n, hit, input, write)
			}
		}
		for _, start := range []string{
			strings.Replace(cacheStart, `"prompt_tokens":100`, `"prompt_tokens":90`, 1),
			strings.Replace(cacheStart, `"cached_tokens":7`, `"cached_tokens":101`, 1),
			strings.Replace(cacheStart, `"c1"`, `"other"`, 1),
		} {
			u := sparseCacheUsage(t, fresh(), start, cacheStop, cacheTail)
			if hit, write, input := usageCacheStats(u); hit != 0 || write != 0 || input != 100 || u.TotalTokens != 105 || u.CompletionTokens != 5 {
				t.Fatalf("unreliable start overrode final usage: %+v", u)
			}
		}
	}
}

// Reject the synthesized DONE on a clean EOF, after inbound has seen every
// upstream event and its finalizer. This is a committed failure, not success.
type sparseCacheFailDone struct{ gin.ResponseWriter }

func (w sparseCacheFailDone) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("data: [DONE]")) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(data)
}

// Observe the actual inputs available to an inbound-only fix. SetInternalResponse
// can allocate an empty details block, so snapshot Usage before it is collected.
type sparseCacheTrace struct {
	model.Inbound
	frames []model.InternalLLMResponse
	ctx    context.Context
	raw    *model.InternalLLMResponse
	wire   string
}

func (s *sparseCacheTrace) TransformStream(ctx context.Context, c *model.InternalLLMResponse) ([]byte, error) {
	frame := *c
	if c.Usage != nil {
		u := *c.Usage
		frame.Usage = &u
	}
	s.frames = append(s.frames, frame)
	return s.Inbound.TransformStream(ctx, c)
}

func (s *sparseCacheTrace) GetInternalResponse(ctx context.Context) (*model.InternalLLMResponse, error) {
	s.ctx = ctx
	r, err := s.Inbound.GetInternalResponse(ctx)
	s.raw = r
	return r, err
}

const sparseCacheModel = "sparse-cache-stream-fixture"

func replaySparseCache(t *testing.T, typ inbound.InboundType, failDone bool, suffix string, events ...string) (*RelayMetrics, *sparseCacheTrace) {
	t.Helper()
	ra, rec, metrics := newObservationTestAttempt(t, true)
	ra.requestModel, ra.internalRequest.Model, metrics.RequestModel = sparseCacheModel, sparseCacheModel, sparseCacheModel
	ra.inboundType = typ
	trace := &sparseCacheTrace{Inbound: inbound.Get(typ)}
	ra.inAdapter = trace
	// Fix only the normally random client envelope, identically on both runs.
	id := "chatcmpl-c1"
	if typ == inbound.InboundTypeOpenAIResponse {
		ra.c.Request.URL.Path = "/v1/responses"
		id = "resp_c1"
	}
	ra.c.Set(clientEnvelopeKey, clientEnvelope{ID: id, Created: 1})
	if failDone {
		ra.c.Writer = sparseCacheFailDone{ra.c.Writer}
	}
	wire := "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" + suffix
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(wire)),
	}
	err := ra.handleStreamResponse(ra.c.Request.Context(), response, &openaiOut.ChatOutbound{})
	if !ra.wroteMeaningfulDownstream || !strings.Contains(rec.Body.String(), `"hi"`) {
		t.Fatalf("lost first content: %v", err)
	}
	if failDone {
		if !errors.Is(err, io.ErrClosedPipe) || strings.Contains(rec.Body.String(), "data: [DONE]") {
			t.Fatalf("expected failed final write, got %v", err)
		}
		ra.finishCommittedFailureMetricsOnly(err)
		ra.collectResponse()
	} else {
		if err != nil || strings.Count(rec.Body.String(), "data: [DONE]") != 1 {
			t.Fatalf("successful stream did not finish once: %v", err)
		}
		ra.commitSuccessfulResponseObservation()
	}
	if metrics.InternalResponse == nil || trace.raw == nil {
		t.Fatal("missing response after collection")
	}
	trace.wire = rec.Body.String()
	return metrics, trace
}

func sparseCacheRelay(t *testing.T, typ inbound.InboundType, failDone bool, suffix string) (int64, *sparseCacheTrace) {
	t.Helper()
	metrics, trace := replaySparseCache(t, typ, failDone, suffix, cacheStart, cacheStop, cacheTail)
	r := metrics.InternalResponse
	if r == nil || r.Usage == nil || r.Usage.CompletionTokens != 5 || r.Usage.TotalTokens != 105 || metrics.Stats.CacheInputToken != 100 || metrics.Stats.CacheWriteToken != 0 {
		t.Fatalf("wrong terminal accounting: %+v", r)
	}
	if trace.ctx == nil || trace.ctx.Err() != nil || len(trace.frames) < 4 || trace.frames[len(trace.frames)-1].Object != "[DONE]" {
		t.Fatal("missing aggregate context or finalizer")
	}
	return metrics.Stats.CacheHitToken, trace
}

func TestSparseCacheUsageRelaySuccess(t *testing.T) {
	for _, typ := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse} {
		for _, suffix := range []string{"", "data: [DONE]\n\n"} {
			if hit, _ := sparseCacheRelay(t, typ, false, suffix); hit != 7 {
				t.Errorf("inbound %v, tail %q: got %d/100, want 7/100", typ, suffix, hit)
			}
		}
	}
}

func TestSparseCacheUsageSettlement(t *testing.T) {
	// Synthetic, in-process rates per million only. Price the actual pre-commit
	// aggregate and the successful observation of that very same stream.
	price.SetLLMPrice(sparseCacheModel, dbmodel.LLMPrice{Input: 10, CacheRead: 2, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(sparseCacheModel, dbmodel.LLMPrice{}) })
	for _, typ := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse} {
		after, trace := replaySparseCache(t, typ, false, "", cacheStart, cacheStop, cacheTail)
		if trace.raw.Usage.PromptTokensDetails != nil || after.InternalResponse.Usage == trace.raw.Usage {
			t.Fatal("changed adapter's sparse terminal snapshot")
		}
		before := &RelayMetrics{RequestModel: sparseCacheModel}
		before.SetInternalResponse(trace.raw, sparseCacheModel)
		for _, tc := range []struct {
			m                   *RelayMetrics
			hit                 int64
			input, read, billed float64
		}{
			{before, 0, 1000e-6, 0, 1100e-6},
			{after, 7, 930e-6, 14e-6, 1044e-6},
		} {
			s, b := tc.m.Stats, tc.m.BillingSnapshot
			t.Logf("%v input=%d hit=%d output=%d plainCost=%.6f readCost=%.6f outputCost=%.6f total=%.6f", typ,
				s.InputToken, s.CacheHitToken, s.OutputToken, b.FinalInputCost, b.FinalCacheReadCost, b.FinalOutputCost, s.InputCost+s.OutputCost)
			if s.InputToken != 100 || s.OutputToken != 5 || s.CacheInputToken != 100 || s.CacheHitToken != tc.hit || s.CacheWriteToken != 0 ||
				math.Abs(b.FinalInputCost-tc.input) > 1e-12 || math.Abs(b.FinalCacheReadCost-tc.read) > 1e-12 ||
				math.Abs(b.FinalOutputCost-100e-6) > 1e-12 || math.Abs(s.InputCost+s.OutputCost-tc.billed) > 1e-12 {
				t.Fatalf("usage or charge mismatch: %+v, %+v", s, b)
			}
		}
		if typ == inbound.InboundTypeOpenAIChat {
			if strings.Count(trace.wire, `"cached_tokens":7`) != 1 || strings.Count(trace.wire, "data: ") != 4 {
				t.Fatal("chat stream repeated the early hit or changed frame count")
			}
		} else if strings.Contains(trace.wire, `"cached_tokens":7`) || strings.Count(trace.wire, `"type":"response.completed"`) != 1 {
			t.Fatal("Responses wire completion was rewritten")
		}
	}
}

func TestSparseCacheUsageSnapshotBoundaries(t *testing.T) {
	with := func(tail, fields string) string {
		return strings.Replace(tail, `"total_tokens":105`, `"total_tokens":105,`+fields, 1)
	}
	zero := with(cacheTail, `"prompt_tokens_details":{"cached_tokens":0}`)
	newer := with(cacheTail, `"prompt_tokens_details":{"cached_tokens":3}`)
	audio := with(cacheTail, `"prompt_tokens_details":{"audio_tokens":4}`)
	timing := strings.Replace(cacheStart, `"cached_tokens":7}}}`, `"cached_tokens":0}},"timings":{"cache_n":7}}`, 1)
	noUsage := `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}]}`
	for _, typ := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse} {
		for _, tc := range []struct {
			name   string
			frames []string
			hit    int64
		}{
			{"explicit zero", []string{cacheStart, cacheStop, zero}, 0},
			{"newer count", []string{cacheStart, cacheStop, newer}, 3},
			{"zero then sparse", []string{cacheStart, zero, cacheStop, cacheTail}, 0},
			{"newer then sparse", []string{cacheStart, newer, cacheStop, cacheTail}, 3},
			{"repeated snapshot", []string{cacheStart, cacheStart, cacheStop, cacheTail}, 7},
			{"after stop", []string{noUsage, cacheStop, newer, cacheTail}, 3},
			{"timings are not a read", []string{timing, cacheStop, cacheTail}, 0},
			{"ambiguous cache write", []string{cacheStart, cacheStop, with(cacheTail, `"cache_creation_input_tokens":0`)}, 0},
			{"model switch", []string{strings.Replace(cacheStart, `"id"`, `"model":"one","id"`, 1), cacheStop, strings.Replace(cacheTail, `"id"`, `"model":"two","id"`, 1)}, 0},
			{"other ID", []string{strings.Replace(cacheStart, "c1", "c2", 1), cacheStop, cacheTail}, 0},
			{"prompt changed", []string{strings.Replace(cacheStart, `"prompt_tokens":100`, `"prompt_tokens":90`, 1), cacheStop, cacheTail}, 0},
			{"invalid count", []string{strings.Replace(cacheStart, `"cached_tokens":7`, `"cached_tokens":101`, 1), cacheStop, cacheTail}, 0},
			{"output rolled back", []string{strings.Replace(cacheStart, `"completion_tokens":1`, `"completion_tokens":9`, 1), cacheStop, cacheTail}, 0},
			{"other convention", []string{cacheStart, cacheStop, strings.Replace(cacheTail, `"prompt_tokens"`, `"input_tokens"`, 1)}, 0},
			{"explicit alias zero", []string{cacheStart, cacheStop, with(cacheTail, `"prompt_cache_hit_tokens":0`)}, 0},
			{"incomplete", []string{cacheStart, strings.Replace(cacheStop, "stop", "length", 1), cacheTail}, 0},
			{"no early read", []string{noUsage, cacheStop, cacheTail}, 0},
		} {
			m, _ := replaySparseCache(t, typ, false, "", tc.frames...)
			if s := m.Stats; s.CacheHitToken != tc.hit || s.CacheInputToken != 100 || s.OutputToken != 5 || s.CacheWriteToken != 0 {
				t.Fatalf("%v %s: %+v", typ, tc.name, s)
			}
		}
		m, trace := replaySparseCache(t, typ, false, "", cacheStart, cacheStop, audio)
		d := m.InternalResponse.Usage.PromptTokensDetails
		if !d.CachedTokensExplicit() || d.CachedTokens != 7 || d.AudioTokens != 4 || trace.raw.Usage.PromptTokensDetails.CachedTokensExplicit() {
			t.Fatalf("audio-only tail lost details or was mutated: %+v", d)
		}
		m, _ = replaySparseCache(t, typ, false, "", noUsage, cacheStop)
		if m.InternalResponse.Usage != nil || m.Stats.CacheHitToken != 0 {
			t.Fatal("invented absent upstream usage")
		}
	}
}

// A failed first SSE attempt and a successful second one can share the
// client envelope. Even the same projected ID and prompt are not proof that
// the earlier cached_tokens belong to the winning response.
func TestSparseCacheUsageRetry(t *testing.T) {
	ra, _, metrics := newObservationTestAttempt(t, false)
	ctx := ra.c.Request.Context()
	run := func(a *relayAttempt, frames ...string) error {
		wire := "data: " + strings.Join(frames, "\n\ndata: ") + "\n\n"
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(wire)),
		}
		return a.handleStreamResponseAsNonStream(ctx, resp, &openaiOut.ChatOutbound{}, 0)
	}
	if err := run(ra, cacheStart); err == nil || ra.wroteMeaningfulDownstream {
		t.Fatalf("expected uncommitted failed attempt: %v", err)
	}
	prev, ok := ra.c.Get(clientEnvelopeKey)
	winner := &relayAttempt{relayRequest: ra.relayRequest}
	newText := `{"id":"c2","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`
	if err := run(winner, newText, strings.Replace(cacheStop, "c1", "c2", 1), strings.Replace(cacheTail, "c1", "c2", 1)); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	winner.commitSuccessfulResponseObservation()
	if curr, _ := winner.c.Get(clientEnvelopeKey); !ok || prev != curr {
		t.Fatal("fixture did not reuse the same projected ID")
	}
	if s := metrics.Stats; s.CacheHitToken != 0 || s.CacheInputToken != 100 || s.OutputToken != 5 {
		t.Fatalf("usage leaked between attempts: %+v", s)
	}
}

func TestSparseCacheUsageSameAttemptReset(t *testing.T) {
	ra, _, m := newObservationTestAttempt(t, true)
	ctx := ra.c.Request.Context()
	out := &openaiOut.ChatOutbound{}
	for i, frame := range []string{cacheStart, cacheStop, cacheTail} {
		if i == 1 {
			// A replacement response on the same attempt, even reusing the
			// upstream ID and prompt count, has no preceding read of its own.
			ra.resetResponseObservationForNewResponse()
		}
		if _, _, err := ra.transformStreamChunk(ctx, frame, out); err != nil {
			t.Fatal(err)
		}
	}
	ra.commitSuccessfulResponseObservation()
	if m.Stats.CacheHitToken != 0 || m.Stats.CacheInputToken != 100 {
		t.Fatalf("carried cache across response reset: %+v", m.Stats)
	}
}

func TestSparseCacheUsageCommittedFailure(t *testing.T) {
	for _, typ := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse} {
		_, success := sparseCacheRelay(t, typ, false, "")
		hit, failed := sparseCacheRelay(t, typ, true, "")
		if hit != 0 {
			t.Errorf("inbound %v: failed terminal write inherited %d cache hits", typ, hit)
		}
		if success.ctx != failed.ctx || !reflect.DeepEqual(success.frames, failed.frames) {
			t.Fatalf("inbound %v: success and failed write had distinguishable inputs", typ)
		}
		tail := success.frames[len(success.frames)-2].Usage
		if tail == nil || tail.CacheReadInputTokensPresent || tail.PromptTokensDetails.CachedTokensExplicit() {
			t.Fatalf("inbound %v: final upstream snapshot was not sparse: %+v", typ, tail)
		}
	}
}
