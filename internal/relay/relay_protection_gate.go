package relay

import dbmodel "github.com/zhizhishu/moxia/internal/model"

// protectionSkip 是 Lane 3 渠道保护门禁的预埋接缝；Lane 0 阶段恒返回 false，保持既有行为零变化。
func (h *relayHandlerPhases) protectionSkip(*dbmodel.Channel) bool {
	return false
}
