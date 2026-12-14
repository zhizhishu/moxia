package requestaudit

import (
	_ "embed"
	"encoding/json"
)

//go:embed reply_guard_preset_vip.json
var vipBrandMoatJSON []byte

// DefaultVIPBrandMoatReplyGuardRules 仅供显式同步；每次反序列化均返回独立切片。
func DefaultVIPBrandMoatReplyGuardRules() []ReplyGuardRule {
	var rules []ReplyGuardRule
	if err := json.Unmarshal(vipBrandMoatJSON, &rules); err != nil {
		panic(err) // 编译时内嵌的预设损坏
	}
	return rules
}

// DefaultVIPBrandMoatReplyGuardRule 保留旧调用签名。新调用使用完整规则列表。
func DefaultVIPBrandMoatReplyGuardRule() ReplyGuardRule {
	return DefaultVIPBrandMoatReplyGuardRules()[0]
}
