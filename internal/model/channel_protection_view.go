package model

// ChannelProtectionState 描述渠道当前的保护与恢复状态，供渠道列表卡片展示。
const (
	ChannelProtectionOK       = "ok"
	ChannelProtectionResting  = "resting"
	ChannelProtectionRiskStop = "risk_stop"
	ChannelProtectionTripped  = "tripped"
)

// ChannelProtectionView 渠道列表快照附带的保护状态视图（不落库，gorm:"-"）。
type ChannelProtectionView struct {
	State    string `json:"state"`
	UntilMs  int64  `json:"until_ms,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Failures int    `json:"failures,omitempty"`
}
