package requestaudit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseConfigDefaultsAndValidation(t *testing.T) {
	cfg, err := ParseConfig(`{"enabled":true,"channel_id":68,"model":"test-audit-model","rules":[{"id":"r1","name":"nsfw","instructions":"是否含违规内容"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.ChannelID != 68 {
		t.Fatalf("cfg = %+v", cfg)
	}
	r := cfg.Rules[0]
	if !r.Enabled || r.Action != ActionBlock || r.Threshold != 0.8 {
		t.Fatalf("defaults wrong: %+v", r)
	}
	for _, bad := range []string{
		`{"rules":[{"id":"","instructions":"x"}]}`,
		`{"rules":[{"id":"a","instructions":""}]}`,
		`{"rules":[{"id":"a","instructions":"x","action":"yeet"}]}`,
		`{"rules":[{"id":"a","instructions":"x","threshold":1.5}]}`,
		`{"rules":[{"id":"a","instructions":"x"},{"id":"a","instructions":"y"}]}`,
	} {
		if _, err := ParseConfig(bad); err == nil {
			t.Fatalf("expected error for %s", bad)
		} else if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("want ErrInvalidConfig, got %v", err)
		}
	}
	if cfg, err := ParseConfig(""); err != nil || cfg == nil || cfg.Enabled {
		t.Fatal("empty config should parse to zero config")
	}
}

// blockRespText 造恰好 n 个字符（rune）的文案，用来卡 MaxBlockMessageRunes 上限。
func blockRespText(runes int) string {
	return strings.Repeat("拒", runes)
}

// TestParseConfigBlockResponse 钉拦截响应口径的解析：方式只认两档（大小写/空白归一，
// 写错就拒），文案按字符数卡上限；旧配置没有这两个键时两个字段都保持空——默认值只在
// 生效口径里补，不写回结构体（升级不能改变旧配置的解析结果）。
func TestParseConfigBlockResponse(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		wantMode string
	}{
		{"", ""},
		{`{"block_response_mode":""}`, ""},
		{`{"block_response_mode":"friendly_refusal"}`, BlockResponseModeFriendly},
		{`{"block_response_mode":"http_400"}`, BlockResponseModeHTTP400},
		{`{"block_response_mode":" HTTP_400 "}`, BlockResponseModeHTTP400},
	} {
		cfg, err := ParseConfig(tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if cfg.BlockResponseMode != tc.wantMode {
			t.Errorf("%s: mode = %q, want %q", tc.raw, cfg.BlockResponseMode, tc.wantMode)
		}
	}
	if _, err := ParseConfig(`{"block_response_mode":"bogus"}`); err == nil || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("a bogus mode must be rejected with ErrInvalidConfig, got %v", err)
	}
	exact := blockRespText(MaxBlockMessageRunes)
	cfg, err := ParseConfig(`{"block_message":"` + exact + `"}`)
	if err != nil {
		t.Fatalf("a %d-character message must be accepted: %v", MaxBlockMessageRunes, err)
	}
	if cfg.BlockMessage != exact || len([]rune(cfg.BlockMessage)) != MaxBlockMessageRunes {
		t.Errorf("message was altered: %d runes, want %d", len([]rune(cfg.BlockMessage)), MaxBlockMessageRunes)
	}
	if _, err := ParseConfig(`{"block_message":"` + blockRespText(MaxBlockMessageRunes+1) + `"}`); err == nil || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("a %d-character message must be rejected, got %v", MaxBlockMessageRunes+1, err)
	}
	// 旧配置（没有这两个键）：字段保持空，不写默认值。
	legacy, err := ParseConfig(`{"enabled":true,"channel_id":68,"model":"m"}`)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.BlockResponseMode != "" || legacy.BlockMessage != "" {
		t.Errorf("legacy config gained defaults in the struct: %q/%q", legacy.BlockResponseMode, legacy.BlockMessage)
	}
	var nilCfg *Config
	if got := nilCfg.EffectiveBlockResponseMode(); got != BlockResponseModeFriendly {
		t.Errorf("nil config mode = %q, want the friendly default", got)
	}
	if got := nilCfg.EffectiveBlockMessage(); got != DefaultBlockMessage {
		t.Errorf("nil config message = %q, want the default text", got)
	}
	for name, fallback := range map[string]*Config{"empty": &Config{}, "legacy": legacy} {
		if fallback.EffectiveBlockResponseMode() != BlockResponseModeFriendly || fallback.EffectiveBlockMessage() != DefaultBlockMessage {
			t.Errorf("%s config must fall back to the friendly defaults", name)
		}
	}
	explicit, err := ParseConfig(`{"block_response_mode":" HTTP_400 ","block_message":"自定义文案"}`)
	if err != nil {
		t.Fatal(err)
	}
	if explicit.EffectiveBlockResponseMode() != BlockResponseModeHTTP400 || explicit.EffectiveBlockMessage() != "自定义文案" {
		t.Errorf("explicit config = %q/%q, want http_400 with the custom text", explicit.EffectiveBlockResponseMode(), explicit.EffectiveBlockMessage())
	}
}

func TestSampleCapsAt24KB(t *testing.T) {
	if got := Sample(make([]byte, MaxSampleBytes+100)); len(got) != MaxSampleBytes {
		t.Fatalf("len = %d", len(got))
	}
	if got := Sample([]byte("short")); string(got) != "short" {
		t.Fatalf("got %q", got)
	}
}

func TestAuditDisabledOrNoRules(t *testing.T) {
	a := NewAuditor(nil, nil)
	out := a.Audit(context.Background(), &Config{Enabled: false}, 68, "gpt-6-luna", []byte("body"))
	if !out.Audited || out.Blocked {
		t.Fatalf("disabled cfg should pass: %+v", out)
	}
	out = a.Audit(context.Background(), &Config{Enabled: true, Rules: []Rule{{ID: "x", Enabled: false, Instructions: "i", Action: "block", Threshold: 0.8}}}, 68, "m", []byte("b"))
	if !out.Audited {
		t.Fatalf("all-disabled rules should pass: %+v", out)
	}
}

func testRules() []Rule {
	return []Rule{
		{ID: "block-rule", Name: "b", Enabled: true, Instructions: "q1", Action: ActionBlock, Threshold: 0.8},
		{ID: "warn-rule", Name: "w", Enabled: true, Instructions: "q2", Action: ActionWarn, Threshold: 0.5},
	}
}

func TestAuditBlockWarnAndBelowThreshold(t *testing.T) {
	caller := func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		if len(qs) != 2 {
			t.Fatalf("questions = %d", len(qs))
		}
		if len(sc.Sample) == 0 {
			t.Fatal("empty sample")
		}
		return map[string]float64{"block-rule": 0.9, "warn-rule": 0.6}, true, nil
	}
	a := NewAuditor(caller, nil)
	cfg := &Config{Enabled: true, Rules: testRules()}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("payload"))
	if !out.Audited || !out.Blocked || len(out.Findings) != 2 {
		t.Fatalf("out = %+v", out)
	}

	caller2 := func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		return map[string]float64{"block-rule": 0.1, "warn-rule": 0}, true, nil
	}
	a2 := NewAuditor(caller2, nil)
	out2 := a2.Audit(context.Background(), cfg, 68, "m", []byte("other-body"))
	if out2.Blocked || len(out2.Findings) != 0 {
		t.Fatalf("below threshold should pass clean: %+v", out2)
	}
}

func TestAuditFailOpenOnError(t *testing.T) {
	a := NewAuditor(func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		return nil, false, errors.New("timeout")
	}, nil)
	out := a.Audit(context.Background(), &Config{Enabled: true, Rules: testRules()}, 68, "m", []byte("x"))
	if out.Audited || out.Blocked {
		t.Fatalf("fail-open expected: %+v", out)
	}
	if !strings.Contains(out.Reason, "timeout") {
		t.Fatalf("reason = %q", out.Reason)
	}
}

func TestFingerprintCacheHitSkipsCaller(t *testing.T) {
	calls := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		calls++
		return map[string]float64{"block-rule": 0.1, "warn-rule": 0}, true, nil
	}, nil)
	cfg := &Config{Enabled: true, Rules: testRules()}
	body := []byte("same body")
	a.Audit(context.Background(), cfg, 68, "m", body)
	out := a.Audit(context.Background(), cfg, 68, "m", body)
	if calls != 1 {
		t.Fatalf("cache miss: caller ran %d times", calls)
	}
	if !out.CacheHit {
		t.Fatalf("expected cache hit: %+v", out)
	}
}

func TestFingerprintCacheExpiresAfter1h(t *testing.T) {
	calls := 0
	a := NewAuditor(func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		calls++
		return map[string]float64{"block-rule": 0.1, "warn-rule": 0}, true, nil
	}, nil)
	now := time.Now()
	a.now = func() time.Time { return now }
	cfg := &Config{Enabled: true, Rules: testRules()}
	body := []byte("b")
	a.Audit(context.Background(), cfg, 68, "m", body)
	now = now.Add(61 * time.Minute)
	a.Audit(context.Background(), cfg, 68, "m", body)
	if calls != 2 {
		t.Fatalf("cache should expire after 1h: caller ran %d times", calls)
	}
}

func TestJoinDecisionsURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.openai.com":    "https://api.openai.com/v1/decisions",
		"https://api.openai.com/":   "https://api.openai.com/v1/decisions",
		"https://api.openai.com/v1": "https://api.openai.com/v1/decisions",
	} {
		got, err := joinDecisionsURL(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got != want {
			t.Fatalf("%s -> %s want %s", in, got, want)
		}
	}
}

// 报告低-1：保留天数必须卡在**可表示范围**内。
//
// 清理按 time.Duration 算（天数 × 24h）：填得离谱时乘出来是负数，purge 会把负数当成
// 「不动」而静默停清——看起来一切正常，数据却一直不清。所以取值方法卡到上限，
// 同时保留原始填写值（运维能看出自己填了个离谱的数）。
func TestRetentionDaysClampToRepresentableRange(t *testing.T) {
	cfg, err := ParseConfig(`{"text_retention_days":200000,"row_retention_days":106752}`)
	if err != nil {
		t.Fatalf("parse config with extreme retention: %v", err)
	}
	if cfg.TextRetentionDays != 200000 || cfg.RowRetentionDays != 106752 {
		t.Fatalf("解析不该丢掉原始填写值，实际 %d/%d", cfg.TextRetentionDays, cfg.RowRetentionDays)
	}
	if got := cfg.SampleTextRetentionDays(); got != MaxRetentionDays {
		t.Fatalf("原文保留天数该卡到上限 %d，实际 %d", MaxRetentionDays, got)
	}
	if got := cfg.RecordRowRetentionDays(); got != MaxRetentionDays {
		t.Fatalf("整行保留天数该卡到上限 %d，实际 %d", MaxRetentionDays, got)
	}
	// 上限本身换成 duration 是正数，上限 +1 天就会溢出成负数（这正是要卡住的那一格）。
	if d := time.Duration(MaxRetentionDays) * 24 * time.Hour; d <= 0 {
		t.Fatalf("上限 %d 天换成 duration 必须是正数，实际 %v", MaxRetentionDays, d)
	}
	// 用 var 强制运行时求值：常量表达式在编译期就因溢出报错，根本跑不到断言。
	overMax := MaxRetentionDays + 1
	if d := time.Duration(overMax) * 24 * time.Hour; d > 0 {
		t.Fatalf("上限 +1 天应当已经溢出，实际 %v（这条上限就没有守住）", d)
	}
}
