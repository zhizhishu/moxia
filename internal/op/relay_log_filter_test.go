package op

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 选路失败留下的审计行绝不能进模型健康统计/排行榜：那是一次配置问题，
// 不是"这个模型挂了"。抓的是 model.RelayLogErrorStrategyRouteSelectionPart
// 这个标记——relay 侧写日志时用它，这里用它排除，两边必须对得上。
func TestRouteUnresolvedLogExcludedFromModelTelemetry(t *testing.T) {
	for _, reason := range []string{"no_candidates", "route_unconfigured"} {
		entry := model.RelayLog{
			ErrorCode: model.RelayLogErrorCodeRouteUnresolved,
			ErrorStrategy: model.RelayLogErrorStrategyRouteSelectionPart +
				";reason=" + reason + ";upstream_forwarded=false",
		}
		if !relayLogExcludedFromModelTelemetry(entry) {
			t.Fatalf("route selection failure (reason=%s) must stay out of model telemetry", reason)
		}
	}
}

// 反向边界：正常的成功日志不能被顺手排除掉，否则统计会静默缺数据。
func TestNormalRelayLogStillCountsTowardModelTelemetry(t *testing.T) {
	entry := model.RelayLog{}
	if relayLogExcludedFromModelTelemetry(entry) {
		t.Fatal("a plain successful log must still count toward model telemetry")
	}
}

// 本地（非上游）错误：现行 moxia_* 与历史 octopus_* 行必须同样被排除。
// 改名只换了写法，语义没变；只认一边等于把一半历史/新行漏进模型健康统计。
func TestLocalErrorCodesExcludedFromTelemetryInBothSpellings(t *testing.T) {
	pairs := [][2]string{
		{model.RelayLogErrorCodeClientCanceled, model.RelayLogErrorCodeClientCanceledLegacy},
		{model.RelayLogErrorCodeClientTimeout, model.RelayLogErrorCodeClientTimeoutLegacy},
		{model.RelayLogErrorCodeChannelCircuitOpen, model.RelayLogErrorCodeChannelCircuitOpenLegacy},
	}
	for _, pair := range pairs {
		for _, code := range pair {
			entry := model.RelayLog{ErrorCode: code}
			if !relayLogExcludedFromModelTelemetry(entry) {
				t.Fatalf("local error code %q must stay out of model telemetry", code)
			}
		}
	}
}

// 三个「上游一次都没打」的内部错误码：历史写法也要能被读侧认得。
func TestPreRoutingErrorCodeDualRead(t *testing.T) {
	if !model.RelayLogErrorCodeIsRequestUnparsable(model.RelayLogErrorCodeRequestUnparsableLegacy) {
		t.Fatal("historical request-unparsable rows must stay readable")
	}
	if !model.RelayLogErrorCodeIsModelNotSupported(model.RelayLogErrorCodeModelNotSupportedLegacy) {
		t.Fatal("historical model-not-supported rows must stay readable")
	}
	if !model.RelayLogErrorCodeIsRouteUnresolved(model.RelayLogErrorCodeRouteUnresolvedLegacy) {
		t.Fatal("historical route-unresolved rows must stay readable")
	}
}
