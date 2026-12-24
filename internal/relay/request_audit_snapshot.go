package relay

import (
	"strings"
	"sync"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 设置由 op 内存读取；前置与输出共用上次健康解析。快照发布后不就地修改。
type auditSnapshot struct {
	mu  sync.Mutex
	raw string
	cfg *requestaudit.Config
}

var auditSettings auditSnapshot

func currentAuditConfig() *requestaudit.Config {
	return auditSettings.resolve(op.SettingGetString(dbmodel.SettingKeyRequestAudit))
}

func (s *auditSnapshot) resolve(raw string, readErr error) *requestaudit.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	if readErr != nil {
		return s.cfg
	}
	if s.cfg != nil && raw == s.raw {
		return s.cfg
	}
	cfg, err := requestaudit.ParseRuntimeConfig(raw)
	s.raw = raw
	if err != nil || strings.TrimSpace(raw) == "null" {
		log.Warnf("request audit: invalid setting; retaining last healthy configuration: %v", err)
		if s.cfg == nil {
			// 冷启动无可回退版本：沿用旧版 fail-open，逐笔记录未审，不伪装成关停或通过。
			s.cfg = &requestaudit.Config{Enabled: true, Scope: requestaudit.ScopeGlobal}
		}
		return s.cfg
	}
	cfg.PrepareLocalRules()
	s.cfg = cfg
	return cfg
}
