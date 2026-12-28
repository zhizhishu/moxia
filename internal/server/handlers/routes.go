package handlers

import "sync"

var registerRoutesOnce sync.Once

// RegisterRoutes declares the handler routes once, in filename order.
// Call it before router.RegisterAll for each engine that uses these routes.
func RegisterRoutes() {
	registerRoutesOnce.Do(func() {
		registerAccessPlanRoutes()
		registerAdminAssistantRoutes()
		registerApikeyRoutes()
		registerBatchImageRoutes()
		registerChannelRoutes()
		registerCircuitProbeRoutes()
		registerCountTokensRoutes()
		registerFingerprintProfileRoutes()
		registerGeminiRoutes()
		registerGuestKeyRoutes()
		registerImagesRoutes()
		registerInterventionRoutes()
		registerLogRoutes()
		registerLogImageRoutes()
		registerMcpRoutes()
		registerMediaTaskRoutes()
		registerMidjourneyRoutes()
		registerMigrationRoutes()
		registerModelRoutes()
		registerModelAuditRoutes()
		registerModelAuditCreativeRoutes()
		registerModelAuditHlwyRoutes()
		registerModelAuditRecordsRoutes()
		registerPromptRuleRoutes()
		registerRawProtocolRoutes()
		registerRealtimeRoutes()
		registerRedactRoutes()
		registerRedeemRoutes()
		registerRedteamLabRoutes()
		registerRedteamLabV2Routes()
		registerRelayRoutes()
		registerRequestAuditRoutes()
		registerRequestControlRoutes()
		registerRoutingTraceRoutes()
		registerSettingRoutes()
		registerStatsRoutes()
		registerTasksRoutes()
		registerUpdateRoutes()
		registerUsageReportRoutes()
		registerUserRoutes()
		registerUserQuotaRoutes()
		registerVideoTaskRoutes()
		registerVideosRoutes()
	})
}
