package handlers

import "github.com/zhizhishu/octopus/internal/jobs/model_audit"

// Manual HTTP and legacy creative callers use the same jobs-owned gate as queue
// execution; never create a handler-local map or gate instance here.
func acquireModelAuditSlot(channelID int, upstreamModel string) (release func(), ok bool) {
	return model_audit.AcquireSlot(channelID, upstreamModel)
}

func modelAuditLockKey(channelID int, upstreamModel string) string {
	return model_audit.SlotKey(channelID, upstreamModel)
}
