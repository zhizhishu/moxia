package relay

import (
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Route B「纯血 Moxia」在会话/路由这一层的三条硬不变量：
//
//  1. 报告出去的 Source 是 moxia:request_fingerprint，**只有这一个**：改名前的
//     octopus:request_fingerprint 常量已删，不再有双口径别名；
//  2. 哈希命名空间随品牌一起换成 moxia-request（**只有这一个**，没有双命名空间分支），
//     逐字节金值钉在 moxia_session_golden_test.go；
//  3. 读侧 fail-closed：来源串没列入「纯优化型」名单就一律当正确性关键，且任何
//     moxia:/octopus: 前缀的弱来源都不能授权未知 previous_response_id。
func TestRequestFingerprintSourceUsesMoxiaNamespace(t *testing.T) {
	if routeSessionKeyHashScope != "moxia-request" {
		t.Fatalf("hash namespace = %q, want moxia-request", routeSessionKeyHashScope)
	}
	if routeSessionSourceRequestFingerprint != "moxia:request_fingerprint" {
		t.Fatalf("reported source = %q, want moxia:request_fingerprint", routeSessionSourceRequestFingerprint)
	}

	// 托管路径（有 InternalLLMRequest）与 raw 路径必须报同一个标签。
	userText := "kick off the conversation"
	managed := deriveManagedClientSessionInfo(nil, &transformermodel.InternalLLMRequest{
		Model: "gpt-5.5",
		Messages: []transformermodel.Message{
			{Role: "user", Content: textMessageContent(userText)},
		},
	})
	if managed.Key == "" || managed.Source != routeSessionSourceRequestFingerprint {
		t.Fatalf("managed fingerprint = %+v, want source %q", managed, routeSessionSourceRequestFingerprint)
	}
	raw := deriveRawProtocolClientSessionInfo(map[string]any{"model": "gpt-5.5", "input": userText})
	if raw.Key == "" || raw.Source != routeSessionSourceRequestFingerprint {
		t.Fatalf("raw fingerprint = %+v, want source %q", raw, routeSessionSourceRequestFingerprint)
	}
}

// route_sticky：托管指纹是「纯优化型」（换渠道只丢缓存命中，不破坏正确性）；本次改名前的
// 旧标签字符串已经不再由任何代码写出，没列入名单的陌生来源一律 fail-closed 归为正确性关键。
func TestRequestFingerprintSourceIsOptimizationOnly(t *testing.T) {
	if isCorrectnessCriticalSessionSource(routeSessionSourceRequestFingerprint) {
		t.Fatalf("source %q must stay optimization-only", routeSessionSourceRequestFingerprint)
	}
	// 真·正确性关键来源不受影响。
	for _, source := range []string{"body:previous_response_id", "header:Session_id", "client_metadata:session_id"} {
		if !isCorrectnessCriticalSessionSource(source) {
			t.Fatalf("source %q must stay correctness-critical", source)
		}
	}
	// 改名前的旧标签已退出（常量删除）：它不再被任何代码产出，万一出现也只会走 default
	// 分支 fail-closed（当正确性关键），而不是被静静归回「纯优化型」。
	if !isCorrectnessCriticalSessionSource("octopus:request_fingerprint") {
		t.Fatal("a retired source label must fail closed (correctness-critical), never unlock spreading")
	}
}

// responses_session：托管指纹是弱来源，不足以让未知 previous_response_id 落到粘性渠道；
// 任何 moxia:/octopus: 前缀的弱来源同样不被信任（前缀守卫按历史标签兜底，fail-closed）。
func TestRequestFingerprintSourceIsUntrustedForUnknownCursor(t *testing.T) {
	for _, source := range []string{routeSessionSourceRequestFingerprint, "", "body:previous_response_id", "moxia:anything", "octopus:anything"} {
		if canTrustSessionSourceForUnknownResponsesCursor(source) {
			t.Fatalf("source %q must not be trusted for an unknown cursor", source)
		}
	}
	for _, source := range []string{"header:Session_id", "header:AH-Thread-Id", "metadata:user_id", "client_metadata:session_id"} {
		if !canTrustSessionSourceForUnknownResponsesCursor(source) {
			t.Fatalf("source %q must stay trusted", source)
		}
	}
}

// 本地错误码的读侧：现行 moxia_* 与历史 octopus_* 指的是同一件事。
func TestLocalErrorCodeDualRead(t *testing.T) {
	pairs := [][2]string{
		{dbmodel.RelayLogErrorCodeClientCanceled, dbmodel.RelayLogErrorCodeClientCanceledLegacy},
		{dbmodel.RelayLogErrorCodeChannelCircuitOpen, dbmodel.RelayLogErrorCodeChannelCircuitOpenLegacy},
		{dbmodel.RelayLogErrorCodeNoAvailableChannel, dbmodel.RelayLogErrorCodeNoAvailableChannelLegacy},
		{dbmodel.RelayLogErrorCodeRouteUnresolved, dbmodel.RelayLogErrorCodeRouteUnresolvedLegacy},
		{dbmodel.RelayLogErrorCodeRequestUnparsable, dbmodel.RelayLogErrorCodeRequestUnparsableLegacy},
		{dbmodel.RelayLogErrorCodeModelNotSupported, dbmodel.RelayLogErrorCodeModelNotSupportedLegacy},
	}
	for _, pair := range pairs {
		if !dbmodel.IsLocalErrorCode(pair[0], pair[0], pair[1]) || !dbmodel.IsLocalErrorCode(pair[1], pair[0], pair[1]) {
			t.Fatalf("dual read failed for %q/%q", pair[0], pair[1])
		}
		if dbmodel.IsLocalErrorCode("something_else", pair[0], pair[1]) {
			t.Fatalf("dual read matched an unrelated code for %q", pair[0])
		}
	}
	if !dbmodel.RelayLogErrorCodeIsRouteUnresolved("octopus_route_unresolved") || !dbmodel.RelayLogErrorCodeIsRouteUnresolved("moxia_route_unresolved") {
		t.Fatal("route-unresolved dual read failed")
	}
}
