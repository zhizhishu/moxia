package requestaudit

import "testing"

// 范围三档真值表（用户 11-28 12:16 第 5 条）：关闭不审；全局全审；指定渠道只审该渠道。
func TestAuditScopeTruthTable(t *testing.T) {
	cases := []struct {
		name      string
		scope     string
		channelIDs []int
		inScope   []int
		outScope  []int
	}{
		{"off audits nothing", ScopeOff, nil, nil, []int{1, 2, 99}},
		{"empty scope reads as off (legacy)", "", nil, nil, []int{1, 2, 99}},
		{"unknown scope reads as off", "bogus", nil, nil, []int{1, 2, 99}},
		{"global audits everything", ScopeGlobal, nil, []int{1, 2, 99}, nil},
		{"channels audits only listed", ScopeChannels, []int{7, 8}, []int{7, 8}, []int{1, 9}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Enabled: true, Scope: tc.scope, ChannelIDs: tc.channelIDs}
			for _, id := range tc.inScope {
				if !cfg.AuditsChannel(id) {
					t.Fatalf("channel %d should be audited in scope %q", id, tc.scope)
				}
			}
			for _, id := range tc.outScope {
				if cfg.AuditsChannel(id) {
					t.Fatalf("channel %d must NOT be audited in scope %q", id, tc.scope)
				}
			}
		})
	}
}

// 指定渠道但列表为空：等于谁都不审（服务端校验本应挡住，这里钉住读取侧口径）。
func TestChannelsScopeEmptyListAuditsNothing(t *testing.T) {
	cfg := &Config{Enabled: true, Scope: ScopeChannels, ChannelIDs: nil}
	if cfg.AuditsChannel(1) {
		t.Fatal("empty channel list must audit nothing")
	}
}

// channel_ids 归一化在解析层：负数/零/重复被过滤，非法 scope 直接拒收。
func TestParseConfigNormalizesChannelIDs(t *testing.T) {
	raw := `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[-1,0,3,3,5],"rules":[{"id":"r1","enabled":true,"instructions":"x","action":"block","threshold":0.5}]}`
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.ChannelIDs) != 2 || cfg.ChannelIDs[0] != 3 || cfg.ChannelIDs[1] != 5 {
		t.Fatalf("channel_ids not normalized: %v", cfg.ChannelIDs)
	}
	if _, err := ParseConfig(`{"enabled":true,"scope":"bogus"}`); err == nil {
		t.Fatal("bogus scope must be rejected at parse time")
	}
}
