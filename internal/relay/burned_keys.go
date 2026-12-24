package relay

// 请求内的「Key 永久耗尽」记账（A03）：只决定本请求的候选名单。
//
// 按渠道熔断档位走（用户拍板）：direct（熔断全关）不记，照常可被后续扫描/救援轮选到；
// gentle / standard 记下后本请求跳过这把 Key、换其它 Key 或渠道（用户要换账号）。
// 扫完后若最终错误仍是永久耗尽，isEligibleForInterventionRescue 判不可救，不进救援循环。
import (
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// burnKey 记下本请求已判「额度永久耗尽」的 Key。
func (m *RelayMetrics) burnKey(channel *dbmodel.Channel, keyID int) {
	if m == nil || channel == nil || channel.ResolveCircuitMode() == dbmodel.CircuitModeDirect || keyID <= 0 {
		return
	}
	if m.burnedKeys == nil {
		m.burnedKeys = make(map[int]struct{}, 2)
	}
	m.burnedKeys[keyID] = struct{}{}
}

// burnKeyIfQuotaExhausted 只在上游明确判定「额度永久耗尽」时记下该 Key（A03）。
// 普通 429（带 Retry-After / try again 文案）不算永久，不会进这个集合。
func (m *RelayMetrics) burnKeyIfQuotaExhausted(channel *dbmodel.Channel, keyID int, err error) {
	if m == nil || err == nil || !isExhaustedQuotaWithoutRetryWindow(upstreamErrorOf(err)) {
		return
	}
	m.burnKey(channel, keyID)
}

// keyBurned 报告这把 Key 是否已在本请求内被判定永久耗尽。
func (m *RelayMetrics) keyBurned(keyID int) bool {
	if m == nil || keyID <= 0 || len(m.burnedKeys) == 0 {
		return false
	}
	_, burned := m.burnedKeys[keyID]
	return burned
}

// dropBurnedKeys 返回剔除已耗尽 Key 后的切片。
//
// 必须同时用在「正常取 Key」与「最后一跳回退（LastResort）」之后：否则回退会把刚判死的
// Key 重新放回候选，等于本请求内又打一次。
func (m *RelayMetrics) dropBurnedKeys(keys []dbmodel.ChannelKey) []dbmodel.ChannelKey {
	if m == nil || len(keys) == 0 || len(m.burnedKeys) == 0 {
		return keys
	}
	kept := make([]dbmodel.ChannelKey, 0, len(keys))
	for _, key := range keys {
		if _, burned := m.burnedKeys[key.ID]; burned {
			continue
		}
		kept = append(kept, key)
	}
	return kept
}
