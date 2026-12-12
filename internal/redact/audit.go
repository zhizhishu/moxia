package redact

import (
	"fmt"
)

// Read-only view of a session's raw→placeholder mapping, for the audit telemetry
// layer. Nothing here mints or restores tokens: it only exposes what the core
// already recorded, so calling it can never change the outbound/restore bytes.

// AuditPair is one raw value and the placeholder this session minted for it.
type AuditPair struct {
	Raw      string
	Token    string
	Detector string
}

// auditPairsScript walks the core's rawToToken Map in insertion (mint) order.
// It is a constant script — no input is interpolated into it.
const auditPairsScript = `(function () {
  const ctx = globalThis.__redactCtx;
  if (!ctx || !ctx.rawToToken) { return []; }
  const out = [];
  ctx.rawToToken.forEach(function (token, raw) { out.push([raw, token, ctx.tokenDetector.get(token)]); });
  return out;
})()`

// AuditPairs returns up to limit raw→placeholder pairs minted by this session, in
// mint order, with the winning detector recorded by the core.
func (s *Session) AuditPairs(limit int) ([]AuditPair, error) {
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vm == nil {
		return nil, fmt.Errorf("redact: session closed")
	}
	value, err := s.vm.RunString(auditPairsScript)
	if err != nil {
		return nil, fmt.Errorf("redact: audit pairs: %w", err)
	}
	exported, ok := value.Export().([]interface{})
	if !ok {
		return nil, fmt.Errorf("redact: audit pairs: unexpected shape %T", value.Export())
	}
	pairs := make([]AuditPair, 0, len(exported))
	for _, item := range exported {
		entry, ok := item.([]interface{})
		if !ok || len(entry) != 3 {
			continue
		}
		raw, _ := entry[0].(string)
		token, _ := entry[1].(string)
		detector, _ := entry[2].(string)
		if raw == "" || token == "" {
			continue
		}
		pairs = append(pairs, AuditPair{Raw: raw, Token: token, Detector: detector})
		if len(pairs) >= limit {
			break
		}
	}
	return pairs, nil
}

// RestoredCount counts distinct placeholders replaced in emitted client replies.
func (s *Session) RestoredCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vm == nil {
		return 0
	}
	return int(s.ctx.ToObject(s.vm).Get("restoredTokens").ToObject(s.vm).Get("size").ToInteger())
}
