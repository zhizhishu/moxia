package relay

import (
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/snapshot/decisionbase"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

type decisionBaseSnapshot struct {
	mu   sync.Mutex
	raw  string
	base decisionbase.Config
}

var decisionSettings decisionBaseSnapshot

func (s *decisionBaseSnapshot) resolve(raw string, readErr error) decisionbase.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	if readErr != nil || s.raw == raw {
		return s.base
	}
	base, err := decisionbase.Decode(raw)
	s.raw = raw
	if err != nil || strings.TrimSpace(raw) == "null" {
		log.Warnf("decision_base: retaining last healthy configuration: %v", err)
		return s.base
	}
	s.base = base
	return base
}

func withDecisionBase(cfg *requestaudit.Config, base decisionbase.Config) *requestaudit.Config {
	if !base.Configured() {
		return cfg
	}
	copy := *cfg
	copy.ChannelID, copy.Model, copy.DecisionTimeout = base.ChannelID, base.Model, base.EffectiveTimeout()
	return &copy
}
