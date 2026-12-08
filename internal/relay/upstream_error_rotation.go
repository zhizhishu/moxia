package relay

import "net/http"

// Candidate-rotation classification for upstream refusals that are about the
// selected credential or the model's availability on it, not about the request
// payload. The unified failure referee turns these into candidate rotation
// (next key / next channel) without the delay-based rescue loop, and they must
// never be treated as deterministic client rejections that stop the sweep.
//
// Shapes mirrored from CLIProxyAPI internal/clienterror/client_error.go:92-97
// (payment and rate-limit statuses are authoritative even when the upstream
// pairs them with a generic invalid_request_error body) and :519-529
// (model_not_found is a credential-model capability mismatch, so the
// credential/provider pair stays eligible for rotation instead of being
// classified as the caller's request fault).
func isCandidateRotationUpstreamError(upErr *upstreamError) bool {
	if upErr == nil {
		return false
	}
	if upErr.StatusCode() == http.StatusPaymentRequired {
		return true
	}
	if isModelNotFoundUpstreamError(upErr) {
		return true
	}
	// 429 quota exhaustion without any retry window: this key is out of quota and
	// waiting will not refill it, but another key/channel may still serve the
	// payload. A quota 429 that carries a Retry-After header or a "try again"
	// instruction stays on the ordinary rate-limit path with its rescue window.
	return isExhaustedQuotaWithoutRetryWindow(upErr)
}

// isModelNotFoundUpstreamError reports the structured "this credential does not
// serve the requested model" code. Exact match only: a bare 404 or a prose
// "not found" message stays a client error, and the generic
// invalid_request_error envelope around the code does not hide it.
func isModelNotFoundUpstreamError(upErr *upstreamError) bool {
	if upErr == nil {
		return false
	}
	code, typ := upstreamErrorFields([]byte(upErr.Body()))
	for _, value := range []string{code, typ} {
		switch normalizeErrorCode(value) {
		case "model_not_found", "model_not_found_error":
			return true
		}
	}
	return false
}
