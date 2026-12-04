package relay

import (
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 本次改名在会话/路由这一层的三条硬不变量：
//
//  1. 报告出去的 Source 变成 moxia:request_fingerprint（新的可见口径）；
//  2. **哈希命名空间**逐字节还是 octopus-request —— 换掉它等于升级当天把所有裸客户端
//     的粘性键重新洗一遍；
//  3. 读侧两个标签同档：新旧都算「纯优化型会话」（route_sticky）且都算「弱来源、
//     不足以信任未知 previous_response_id」（responses_session）。
func TestRequestFingerprintSourceRenameKeepsHashNamespace(t *testing.T) {
	if routeSessionKeyHashScope != "octopus-request" {
		t.Fatalf("hash namespace rotated: %q, must stay octopus-request", routeSessionKeyHashScope)
	}
	if routeSessionSourceRequestFingerprint != "moxia:request_fingerprint" {
		t.Fatalf("reported source = %q, want moxia:request_fingerprint", routeSessionSourceRequestFingerprint)
	}
	if routeSessionSourceRequestFingerprintLegacy != "octopus:request_fingerprint" {
		t.Fatalf("legacy source = %q, want octopus:request_fingerprint", routeSessionSourceRequestFingerprintLegacy)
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

// route_sticky：新旧标签都必须是「纯优化型」（换渠道只丢缓存命中，不破坏正确性）。
func TestBothFingerprintSourcesAreOptimizationOnly(t *testing.T) {
	for _, source := range []string{routeSessionSourceRequestFingerprint, routeSessionSourceRequestFingerprintLegacy} {
		if isCorrectnessCriticalSessionSource(source) {
			t.Fatalf("source %q must stay optimization-only", source)
		}
	}
	// 真·正确性关键来源不受影响。
	for _, source := range []string{"body:previous_response_id", "header:Session_id", "client_metadata:session_id"} {
		if !isCorrectnessCriticalSessionSource(source) {
			t.Fatalf("source %q must stay correctness-critical", source)
		}
	}
}

// responses_session：新旧标签都是弱来源，都不足以让未知 previous_response_id 落到粘性渠道。
func TestBothFingerprintSourcesAreUntrustedForUnknownCursor(t *testing.T) {
	for _, source := range []string{routeSessionSourceRequestFingerprint, routeSessionSourceRequestFingerprintLegacy, "", "body:previous_response_id", "moxia:anything", "octopus:anything"} {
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
