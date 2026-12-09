package model

import (
	"errors"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/snapshot/auditconfig"
)

// 方案维度范围（Track 4）的保存侧契约：新字段必须是正整数、pair 必须双正、显式
// channels/custom 范围不能三来源全空。读取侧（requestaudit.ParseConfig）对这些脏值
// 只静默丢弃（少审），保存侧必须拒收——两边口径写在这里，避免「存进去了其实没生效」。
func TestValidateRequestAuditConfigRejectsInvalidScopeTargets(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"zero plan id", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_ids":[0]}`, "plan_ids"},
		{"negative plan id", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_ids":[11,-1]}`, "plan_ids"},
		{"zero exclude plan id", `{"enabled":true,"channel_id":68,"model":"m","scope":"global","exclude_plan_ids":[0]}`, "exclude_plan_ids"},
		{"negative exclude channel id", `{"enabled":true,"channel_id":68,"model":"m","scope":"global","exclude_channel_ids":[-7]}`, "exclude_channel_ids"},
		{"pair without plan", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_channels":[{"plan_id":0,"channel_id":7}]}`, "plan_channels"},
		{"pair without channel", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_channels":[{"plan_id":11}]}`, "plan_channels"},
		{"negative exclude pair", `{"enabled":true,"channel_id":68,"model":"m","scope":"global","exclude_plan_channels":[{"plan_id":11,"channel_id":-7}]}`, "exclude_plan_channels"},
		{"channels with empty includes", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels"}`, "channels scope"},
		{"custom with empty includes", `{"enabled":true,"channel_id":68,"model":"m","scope":"custom"}`, "channels scope"},
		// 旧字段 channel_ids 的脏值团伙：全 0/负、或 [null]（JSON null 解成 0），
		// len()>0 但读侧归一后一条不剩 = scope off；不靠别的坏字段掩盖。
		{"legacy channel ids all dirty", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[0,-1]}`, "channels scope"},
		{"legacy channel ids null entry", `{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[null]}`, "channels scope"},
		{"custom with only dirty channel ids", `{"enabled":true,"channel_id":68,"model":"m","scope":"custom","channel_ids":[-7]}`, "channels scope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRequestAuditConfig(tc.raw)
			if err == nil {
				t.Fatalf("%s must be rejected on save", tc.raw)
			}
			if !errors.Is(err, ErrInvalidRequestAuditConfig) {
				t.Fatalf("missing model error sentinel: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name %q", err.Error(), tc.want)
			}
		})
	}
}

// 合法形状：三种包含来源任一非空即可；global 不需要包含；停用的配置不做范围校验。
func TestValidateRequestAuditConfigAcceptsScopeTargets(t *testing.T) {
	for _, raw := range []string{
		`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[7]}`,
		// 历史 channel_ids 混着 0/负数：读写两侧都不拒（读侧归一保留 7），旧行为不变。
		`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","channel_ids":[7,0,-1]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"custom","channel_ids":[7,-3]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_ids":[11]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_channels":[{"plan_id":11,"channel_id":7}]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"channels","plan_ids":[11],"exclude_channel_ids":[9],"exclude_plan_channels":[{"plan_id":12,"channel_id":7}]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"global","exclude_plan_ids":[12]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"global","exclude_channel_ids":[9],"exclude_plan_channels":[{"plan_id":12,"channel_id":7}]}`,
		// custom 是 channels 的同义写法：读侧按 channels 读，保存侧也不能因为同义字拒存。
		`{"enabled":true,"channel_id":68,"model":"m","scope":"custom","plan_ids":[11]}`,
		`{"enabled":true,"channel_id":68,"model":"m","scope":"Custom","channel_ids":[7]}`,
		// 停用配置不选范围是合法的（旧配置「关着」的形状）。
		`{"enabled":false,"scope":"channels"}`,
	} {
		if err := ValidateRequestAuditConfig(raw); err != nil {
			t.Fatalf("%s must be accepted, got %v", raw, err)
		}
	}
}

// 既有校验口径一格不动：不含新字段的输入，保存侧错误必须与 auditconfig 逐字相同
// （runtime_test.go 的保存/解析对比就靠这条）。这里直接跟 auditconfig 对比，逐字节锁住。
func TestValidateRequestAuditConfigKeepsAuditconfigErrorsVerbatim(t *testing.T) {
	for _, raw := range []string{
		"", "null", "{}", "[]", "{", `{"enabled":true}`, `{"scope":"bad"}`,
		`{"enabled":true,"channel_id":1,"model":"m"}`,
		`{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":0.5}}}`,
		`{"openai":{"channel_id":0}}`, `{"openai":{"channel_id":1,"model":" "}}`,
		`{"openai":{"channel_id":1,"model":"m","category_thresholds":{"unknown":0.5}}}`,
		`{"openai":{"channel_id":1,"model":"m","category_thresholds":{"hate":0}}}`,
		`{"rules":[{"id":"a","instructions":"q"}]}`, `{"rules":[{"id":"a","literals":[" "]}]}`,
		`{"rules":[{"id":"a","literals":["x"]}]}`, `{"rules":[{"id":"a","instructions":"q","threshold":0}]}`,
		`{"rules":[{"id":"a","instructions":"q","action":"bad"}]}`, `{"rules":[{"id":" "}]}`,
		`{"rules":[{"id":"a","instructions":"q"},{"id":"a","instructions":"q"}]}`,
		`{"text_retention_days":"bad"}`, `{"rules":[null]}`, `{"rules":[{"id":7}]}`,
		`{"openai":{"channel_id":"bad"}}`,
	} {
		want := auditconfig.Validate(raw)
		got := ValidateRequestAuditConfig(raw)
		if (got == nil) != (want == nil) {
			t.Fatalf("%q: got %v, want %v", raw, got, want)
		}
		if got != nil && got.Error() != want.Error() {
			t.Fatalf("%q: got %q, want %q", raw, got.Error(), want.Error())
		}
	}
}
