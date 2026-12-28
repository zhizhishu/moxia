package requestaudit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// usage_test.go — 计量口径（next-1130 第 8 件计量补全）：实报/估算/缺失/部分、
// 多图逐批派发与用量累计、缓存命中零派发、显式零与缺用量分开。

func TestModerationCallerParsesUsage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		wantNil  bool
		want     TokenUsage
	}{
		{
			name:     "prompt completion with cache details",
			response: `{"results":[{"flagged":false,"categories":{},"category_scores":{}}],"usage":{"prompt_tokens":12,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":2},"cache_write_tokens":1}}`,
			want:     TokenUsage{InputTokens: 12, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: 1},
		},
		{
			name:     "input output",
			response: `{"results":[{"flagged":false,"categories":{},"category_scores":{}}],"usage":{"input_tokens":20,"output_tokens":4}}`,
			want:     TokenUsage{InputTokens: 20, OutputTokens: 4},
		},
		{
			name:     "explicit zero",
			response: `{"results":[{"flagged":false,"categories":{},"category_scores":{}}],"usage":{"prompt_tokens":0,"completion_tokens":0}}`,
			want:     TokenUsage{},
		},
		{
			name:     "usage absent is not zero",
			response: `{"results":[{"flagged":false,"categories":{},"category_scores":{}}]}`,
			wantNil:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withModerationServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.response))
			}, func(caller OpenAIModerationCaller) {
				result, called, err := caller(context.Background(), 70, "omni-moderation-latest", moderationTextInput("usage fixture"))
				if err != nil || !called || result == nil {
					t.Fatalf("err=%v called=%v result=%+v", err, called, result)
				}
				if tc.wantNil {
					if result.Usage != nil {
						t.Fatalf("usage = %+v, want nil when the response has no usage object", result.Usage)
					}
					return
				}
				if result.Usage == nil || *result.Usage != tc.want {
					t.Fatalf("usage = %+v, want %+v", result.Usage, tc.want)
				}
			})
		})
	}
}

func TestDecisionsCallerReportsUsagePresence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		response     string
		wantReported bool
		wantIn       int64
		wantOut      int64
	}{
		{
			name:         "explicit zero usage",
			response:     `{"answers":[{"name":"r1","probability":0.1}],"usage":{"input_tokens":0,"output_tokens":0}}`,
			wantReported: true,
		},
		{
			name:     "missing usage",
			response: `{"answers":[{"name":"r1","probability":0.1}]}`,
		},
		{
			name:         "reported usage",
			response:     `{"answers":[{"name":"r1","probability":0.1}],"usage":{"input_tokens":12,"output_tokens":3}}`,
			wantReported: true,
			wantIn:       12,
			wantOut:      3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withModerationServer(t, func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/v1/decisions") {
					t.Errorf("path = %s, want /v1/decisions", r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.response))
			}, func(_ OpenAIModerationCaller) {
				caller := NewChannelDecisionsCaller(fakeResolver)
				var usage DecisionUsage
				answers, called, err := caller(context.Background(), SampleContext{
					ChannelID: 1, Model: "fixture-decisions", Sample: []byte("x"), Usage: &usage,
				}, []Question{{RuleID: "r1", Query: "q"}})
				if err != nil || !called || answers["r1"] != 0.1 {
					t.Fatalf("answers=%v called=%v err=%v", answers, called, err)
				}
				if usage.Reported != tc.wantReported || usage.InputTokens != tc.wantIn || usage.OutputTokens != tc.wantOut {
					t.Fatalf("usage = %+v, want reported=%t input=%d output=%d", usage, tc.wantReported, tc.wantIn, tc.wantOut)
				}
			})
		})
	}
}

func TestDecisionUsageStates(t *testing.T) {
	cfg := &Config{
		Enabled: true, ChannelID: 68,
		Rules: []Rule{{ID: "r1", Enabled: true, Instructions: "q", Action: ActionBlock, Threshold: 0.8}},
	}
	for _, tc := range []struct {
		name          string
		caller        DecisionsCaller
		wantCalled    bool
		wantAudited   bool
		wantState     string
		wantEstimated bool
		wantMissing   int64
		wantInput     int64
		wantSamples   int
	}{
		{
			name: "explicit zero is reported",
			caller: func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
				sc.Usage.Reported = true
				return map[string]float64{"r1": 0.1}, true, nil
			},
			wantCalled: true, wantAudited: true, wantState: UsageStateReported, wantSamples: 1,
		},
		{
			name: "missing usage on success keeps estimate",
			caller: func(_ context.Context, _ SampleContext, _ []Question) (map[string]float64, bool, error) {
				return map[string]float64{"r1": 0.1}, true, nil
			},
			wantCalled: true, wantAudited: true, wantState: UsageStateEstimated, wantEstimated: true, wantMissing: 1,
		},
		{
			name: "reported values are not estimated",
			caller: func(_ context.Context, sc SampleContext, _ []Question) (map[string]float64, bool, error) {
				sc.Usage.InputTokens, sc.Usage.OutputTokens = 12, 3
				return map[string]float64{"r1": 0.1}, true, nil
			},
			wantCalled: true, wantAudited: true, wantState: UsageStateReported, wantInput: 12, wantSamples: 1,
		},
		{
			name: "error without usage is missing",
			caller: func(_ context.Context, _ SampleContext, _ []Question) (map[string]float64, bool, error) {
				return nil, true, errors.New("boom")
			},
			wantCalled: true, wantState: UsageStateMissing, wantMissing: 1,
		},
		{
			name: "error before dispatch is none",
			caller: func(_ context.Context, _ SampleContext, _ []Question) (map[string]float64, bool, error) {
				return nil, false, errors.New("marshal")
			},
			wantState: UsageStateNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := NewAuditor(tc.caller, nil).Audit(context.Background(), cfg, 68, "m", []byte("hello usage"))
			if len(out.Methods) != 1 {
				t.Fatalf("methods = %+v, want one decisions method", out.Methods)
			}
			method := out.Methods[0]
			if method.Called != tc.wantCalled || method.Audited != tc.wantAudited || method.UsageState != tc.wantState ||
				method.Estimated != tc.wantEstimated || method.MissingUsageCalls != tc.wantMissing || len(method.UsageSamples) != tc.wantSamples {
				t.Fatalf("method = %+v, want called=%t audited=%t state=%s estimated=%t missing=%d samples=%d",
					method, tc.wantCalled, tc.wantAudited, tc.wantState, tc.wantEstimated, tc.wantMissing, tc.wantSamples)
			}
			wantDispatch := int64(0)
			if tc.wantCalled {
				wantDispatch = 1
			}
			if method.DispatchCount != wantDispatch {
				t.Fatalf("dispatch count = %d, want %d", method.DispatchCount, wantDispatch)
			}
			if tc.wantEstimated {
				if method.InputTokens != estInputTokens(len(method.Sample)) || method.InputTokens == 0 {
					t.Fatalf("estimated input tokens = %d, want %d", method.InputTokens, estInputTokens(len(method.Sample)))
				}
			} else if method.InputTokens != tc.wantInput {
				t.Fatalf("input tokens = %d, want %d", method.InputTokens, tc.wantInput)
			}
		})
	}
}

func TestModerationMultiAccounting(t *testing.T) {
	cfg := multiImageConfig(map[string]float64{"violence": 0.5})
	t.Run("all batches reported", func(t *testing.T) {
		fixture := &multiImageFixture{reply: func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
			return &ModerationResult{
				Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": 0.1},
				Usage: &TokenUsage{InputTokens: 10, OutputTokens: 1},
			}, true, nil
		}}
		out := multiImageAudit(t, context.Background(), fixture, cfg, multiImageBody(t, "three images", 3))
		method := multiImageOpenAIMethod(t, out)
		if !method.Called || method.DispatchCount != 3 || method.MissingUsageCalls != 0 || method.UsageState != UsageStateReported ||
			method.InputTokens != 30 || method.OutputTokens != 3 || len(method.UsageSamples) != 3 || method.CacheHit {
			t.Fatalf("method = %+v, want 3 reported batches", method)
		}
	})
	t.Run("partial failure keeps dispatch and known usage", func(t *testing.T) {
		fixture := &multiImageFixture{reply: func(_ context.Context, batch ModerationInput) (*ModerationResult, bool, error) {
			if len(batch.Images) == 1 && batch.Images[0] == multiImageURL(1) {
				return nil, true, errors.New("moderations upstream status 429")
			}
			return &ModerationResult{
				Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": 0.1},
				Usage: &TokenUsage{InputTokens: 10, OutputTokens: 1},
			}, true, nil
		}}
		out := multiImageAudit(t, context.Background(), fixture, cfg, multiImageBody(t, "two images", 2))
		method := multiImageOpenAIMethod(t, out)
		if !method.Called || !method.Audited || method.DispatchCount != 2 || method.MissingUsageCalls != 1 ||
			method.UsageState != UsageStatePartial || method.InputTokens != 10 || method.OutputTokens != 1 || len(method.UsageSamples) != 1 {
			t.Fatalf("method = %+v, want partial usage with dispatch=2 missing=1", method)
		}
	})
	t.Run("all batches failed still keeps dispatch count", func(t *testing.T) {
		fixture := &multiImageFixture{reply: func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
			return nil, true, errors.New("moderations upstream status 429")
		}}
		out := multiImageAudit(t, context.Background(), fixture, cfg, multiImageBody(t, "two images", 2))
		method := multiImageOpenAIMethod(t, out)
		if method.Audited || !method.Called || method.DispatchCount != 2 || method.MissingUsageCalls != 2 ||
			method.UsageState != UsageStateMissing || method.InputTokens != 0 || len(method.UsageSamples) != 0 {
			t.Fatalf("method = %+v, want all-failed missing usage with dispatch=2", method)
		}
	})
	t.Run("not dispatched has zero count", func(t *testing.T) {
		fixture := &multiImageFixture{reply: func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
			return nil, false, errors.New("audit channel gate closed")
		}}
		out := multiImageAudit(t, context.Background(), fixture, cfg, multiImageBody(t, "two images", 2))
		method := multiImageOpenAIMethod(t, out)
		if method.Audited || method.Called || method.DispatchCount != 0 || method.MissingUsageCalls != 0 ||
			method.UsageState != UsageStateNone || len(method.UsageSamples) != 0 {
			t.Fatalf("method = %+v, want no dispatch", method)
		}
	})
	t.Run("single success without usage is missing", func(t *testing.T) {
		fixture := &multiImageFixture{reply: func(context.Context, ModerationInput) (*ModerationResult, bool, error) {
			return &ModerationResult{
				Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": 0.1},
			}, true, nil
		}}
		out := multiImageAudit(t, context.Background(), fixture, cfg, multiImageBody(t, "text only", 0))
		method := multiImageOpenAIMethod(t, out)
		if !method.Called || method.DispatchCount != 1 || method.MissingUsageCalls != 1 || method.UsageState != UsageStateMissing || len(method.UsageSamples) != 0 {
			t.Fatalf("method = %+v, want missing usage for a response without usage", method)
		}
	})
}

func TestModerationCacheHitHasNoDispatch(t *testing.T) {
	calls := 0
	a := NewAuditor(nil, func(context.Context, int, string, ModerationInput) (*ModerationResult, bool, error) {
		calls++
		return &ModerationResult{
			Categories: map[string]bool{"violence": false}, CategoryScores: map[string]float64{"violence": 0.1},
			Usage: &TokenUsage{InputTokens: 5},
		}, true, nil
	})
	cfg := multiImageConfig(map[string]float64{"violence": 0.5})
	body := multiImageBody(t, "cache fixture", 0)
	first := multiImageOpenAIMethod(t, a.Audit(context.Background(), cfg, 0, "", body))
	if !first.Called || first.DispatchCount != 1 || first.CacheHit || first.UsageState != UsageStateReported || first.MissingUsageCalls != 0 {
		t.Fatalf("first method = %+v, want one dispatched reported call", first)
	}
	second := multiImageOpenAIMethod(t, a.Audit(context.Background(), cfg, 0, "", body))
	if second.Called || second.DispatchCount != 0 || !second.CacheHit || second.UsageState != UsageStateNone ||
		second.MissingUsageCalls != 0 || len(second.UsageSamples) != 0 {
		t.Fatalf("second method = %+v, want cached result with no dispatch", second)
	}
	if calls != 1 {
		t.Fatalf("moderation calls = %d, want 1 (second request must hit the result cache)", calls)
	}
}
