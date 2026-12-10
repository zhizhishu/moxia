package model

import "testing"

// 「用户 × 方案 请求次数限制」的口径测试（next-1129b 第 2 件）：
//   - 全站默认那一层是 JSON，负数和越界值一律拒绝（不存在「负数静默=不限」这条路）；
//   - 0 = 不限，四档全 0 时整层等于不限（闸门连计数都不做）；老 JSON 里没有的 max_tpm /
//     max_concurrent 键解出来是 0（升级后行为不变）；
//   - 方案层覆盖有请求数 / 成功数 / TPM / 最大并发四档，四档全 0 = 没覆盖（跟随全站默认）。
func TestRequestLimitConfigParseAndValidate(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
		want    RequestLimitConfig
	}{
		{name: "empty means出厂默认", raw: "", want: DefaultRequestLimitConfig()},
		{name: "blank means出厂默认", raw: "   ", want: DefaultRequestLimitConfig()},
		{name: "disabled with zeros", raw: `{"enabled":false,"window_minutes":1,"max_requests":0,"max_success":0}`, want: RequestLimitConfig{Enabled: false, WindowMinutes: 1}},
		{name: "enabled 60/min", raw: `{"enabled":true,"window_minutes":5,"max_requests":60,"max_success":50}`, want: RequestLimitConfig{Enabled: true, WindowMinutes: 5, MaxRequests: 60, MaxSuccess: 50}},
		{name: "upper window bound", raw: `{"enabled":true,"window_minutes":1440,"max_requests":1,"max_success":0}`, want: RequestLimitConfig{Enabled: true, WindowMinutes: 1440, MaxRequests: 1}},
		{name: "new keys parsed", raw: `{"enabled":true,"window_minutes":1,"max_tpm":2000,"max_concurrent":5}`, want: RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxTPM: 2000, MaxConcurrent: 5}},
		{name: "old json without the new keys reads as zero", raw: `{"enabled":true,"window_minutes":1,"max_requests":3,"max_success":2}`, want: RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 3, MaxSuccess: 2, MaxTPM: 0, MaxConcurrent: 0}},
		{name: "negative tpm rejected", raw: `{"enabled":true,"window_minutes":1,"max_tpm":-1}`, wantErr: true},
		{name: "negative max_concurrent rejected", raw: `{"enabled":true,"window_minutes":1,"max_concurrent":-2}`, wantErr: true},
		{name: "tpm above ceiling rejected", raw: `{"enabled":true,"window_minutes":1,"max_tpm":100000001}`, wantErr: true},
		{name: "max_concurrent above ceiling rejected", raw: `{"enabled":true,"window_minutes":1,"max_concurrent":100001}`, wantErr: true},
		{name: "negative requests rejected", raw: `{"enabled":true,"window_minutes":1,"max_requests":-1}`, wantErr: true},
		{name: "negative success rejected", raw: `{"enabled":true,"window_minutes":1,"max_success":-5}`, wantErr: true},
		{name: "negative window rejected", raw: `{"enabled":true,"window_minutes":-1,"max_requests":10}`, wantErr: true},
		{name: "window above ceiling rejected", raw: `{"enabled":true,"window_minutes":1441,"max_requests":10}`, wantErr: true},
		{name: "enabled needs a positive window", raw: `{"enabled":true,"window_minutes":0,"max_requests":10}`, wantErr: true},
		{name: "count above ceiling rejected", raw: `{"enabled":true,"window_minutes":1,"max_requests":100000001}`, wantErr: true},
		{name: "bad json rejected", raw: `{"enabled":`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRequestLimitConfig(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseRequestLimitConfig(%q) must fail, got %+v", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRequestLimitConfig(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseRequestLimitConfig(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

// 出厂默认必须整层关着（升级后行为不变），并且默认值自己要通过校验
// （DefaultSettings 会被启动时的 seed 直接写进库）。
func TestRequestLimitDefaultIsDisabledAndValid(t *testing.T) {
	def := DefaultRequestLimitConfig()
	if def.Enabled {
		t.Fatalf("出厂默认必须关闭，got %+v", def)
	}
	if !def.Unlimited() {
		t.Fatalf("出厂默认必须等于「不限」，got %+v", def)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("出厂默认必须通过校验: %v", err)
	}
	parsed, err := ParseRequestLimitConfig(DefaultRequestLimitSettingValue())
	if err != nil {
		t.Fatalf("settings 出厂 JSON 必须能解析回来: %v", err)
	}
	if parsed != def {
		t.Fatalf("出厂 JSON 往返不一致: %+v != %+v", parsed, def)
	}
	// 这个开关真的只管「有没有配上限」：0/0 = 不限，哪怕 enabled=true。
	if !(RequestLimitConfig{Enabled: true, WindowMinutes: 1}).Unlimited() {
		t.Fatalf("两项都为 0 时必须等于不限")
	}
	if (RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxSuccess: 1}).Unlimited() {
		t.Fatalf("只要有一项 > 0 就不是不限")
	}
	// 只配 TPM / 只配并发也是「有限制」的一层，闸门不能把它当不限跳过。
	if (RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxTPM: 1}).Unlimited() {
		t.Fatalf("只配了 TPM 就不是不限")
	}
	if (RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxConcurrent: 1}).Unlimited() {
		t.Fatalf("只配了最大并发就不是不限")
	}
}

// 新增的两档（TPM / 最大并发）各有自己的校验：0 = 不限，负数与越界都拒。
func TestValidateRequestLimitTPMAndMaxConcurrent(t *testing.T) {
	for _, tpm := range []int{0, 1, RequestLimitMaxCount} {
		if err := ValidateRequestLimitTokens(tpm); err != nil {
			t.Fatalf("ValidateRequestLimitTokens(%d) must pass: %v", tpm, err)
		}
	}
	for _, tpm := range []int{-1, RequestLimitMaxCount + 1} {
		if err := ValidateRequestLimitTokens(tpm); err == nil {
			t.Fatalf("ValidateRequestLimitTokens(%d) must fail", tpm)
		}
	}
	for _, n := range []int{0, 1, RequestLimitMaxConcurrent} {
		if err := ValidateRequestLimitMaxConcurrent(n); err != nil {
			t.Fatalf("ValidateRequestLimitMaxConcurrent(%d) must pass: %v", n, err)
		}
	}
	for _, n := range []int{-1, RequestLimitMaxConcurrent + 1} {
		if err := ValidateRequestLimitMaxConcurrent(n); err == nil {
			t.Fatalf("ValidateRequestLimitMaxConcurrent(%d) must fail", n)
		}
	}
}

// 方案层：0 = 跟随全站默认，四项都 0 = 没覆盖。
func TestRequestLimitLayerCountsOverrides(t *testing.T) {
	if (RequestLimitLayerCounts{}).Overrides() {
		t.Fatalf("四项都为 0 = 没覆盖")
	}
	if !(RequestLimitLayerCounts{Requests: 60}).Overrides() {
		t.Fatalf("单独覆盖请求数也要算覆盖")
	}
	if !(RequestLimitLayerCounts{Success: 50}).Overrides() {
		t.Fatalf("单独覆盖成功数也要算覆盖")
	}
	if !(RequestLimitLayerCounts{TPM: 5000}).Overrides() {
		t.Fatalf("单独覆盖 TPM 也要算覆盖")
	}
	if !(RequestLimitLayerCounts{MaxConcurrent: 4}).Overrides() {
		t.Fatalf("单独覆盖最大并发也要算覆盖")
	}
}

// 用户例外层的周期：未启用允许 0（= 还没填，闸门回退全站默认），启用时必须 ≥ 1。
func TestValidateRequestLimitWindow(t *testing.T) {
	cases := []struct {
		name     string
		minutes  int
		required bool
		wantErr  bool
	}{
		{name: "未启用允许空白", minutes: 0},
		{name: "启用时至少一分钟", minutes: 1, required: true},
		{name: "启用时 0 非法", minutes: 0, required: true, wantErr: true},
		{name: "负数永远非法", minutes: -1, wantErr: true},
		{name: "负数即使启用也非法", minutes: -1, required: true, wantErr: true},
		{name: "上限 1440 合法", minutes: 1440, required: true},
		{name: "超过 1440 非法", minutes: 1441, required: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRequestLimitWindow(tc.minutes, tc.required)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidateRequestLimitWindow(%d, %v) 必须报错", tc.minutes, tc.required)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateRequestLimitWindow(%d, %v): %v", tc.minutes, tc.required, err)
			}
		})
	}
}
