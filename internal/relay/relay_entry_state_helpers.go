package relay

import "strings"

func (h *relayHandlerPhases) sanitizeRoutingError(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return truncateUTF8(clientSafeUpstreamMessage(text, h.attemptSecrets...), 512)
}

func normalizeRoutingTryStatus(status string) string {
	switch status {
	case "trying", "success", "error", "skipped", "circuit_open", "resting", "risk_stop":
		return status
	default:
		return "error"
	}
}

func normalizeRoutingTraceStatus(status string) string {
	switch status {
	case "success", "failed", "canceled", "blocked":
		return status
	default:
		return "failed"
	}
}
