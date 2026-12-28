package relay

// 管理员可控的短期、进程内 scoped debug 授权。
//
// 授权只保存在当前进程内存：重启即清空，不读写数据库/设置，不改变 log_mode。
// 到期或显式关闭后，后续请求不再挂载 scoped 记录器；仍复用
// scoped_debug_capture.go 的安全投影与记录器，不另建采集路径。

import (
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	errScopedDebugGrantInvalidAPIKeyID = errors.New("scoped debug capture requires a positive api key id")
	errScopedDebugGrantInvalidTTL      = errors.New("scoped debug capture requires a positive ttl")
)

// ScopedDebugGrant 是某个正整数 API Key ID 的进程内短期诊断授权。
type ScopedDebugGrant struct {
	APIKeyID  int
	EnabledAt time.Time
	ExpiresAt time.Time
}

var (
	scopedDebugGrantMu sync.RWMutex
	scopedDebugGrants  = map[int]ScopedDebugGrant{}
)

// EnableScopedDebugGrant 为指定 API Key ID 开启（或刷新）短期安全诊断。
// 同一 ID 重复开启会替换旧窗口；到期或显式关闭后停止为新请求挂载记录器。
func EnableScopedDebugGrant(apiKeyID int, ttl time.Duration) (ScopedDebugGrant, error) {
	if apiKeyID <= 0 {
		return ScopedDebugGrant{}, errScopedDebugGrantInvalidAPIKeyID
	}
	if ttl <= 0 {
		return ScopedDebugGrant{}, errScopedDebugGrantInvalidTTL
	}
	now := time.Now()
	grant := ScopedDebugGrant{
		APIKeyID:  apiKeyID,
		EnabledAt: now,
		ExpiresAt: now.Add(ttl),
	}
	scopedDebugGrantMu.Lock()
	pruneExpiredScopedDebugGrantsLocked(now)
	scopedDebugGrants[apiKeyID] = grant
	scopedDebugGrantMu.Unlock()
	return grant, nil
}

// DisableScopedDebugGrant 提前关闭指定 API Key ID 的诊断授权；
// 返回是否确实移除了一个尚未过期的授权（幂等）。
func DisableScopedDebugGrant(apiKeyID int) (bool, error) {
	if apiKeyID <= 0 {
		return false, errScopedDebugGrantInvalidAPIKeyID
	}
	now := time.Now()
	scopedDebugGrantMu.Lock()
	defer scopedDebugGrantMu.Unlock()
	grant, ok := scopedDebugGrants[apiKeyID]
	if !ok {
		return false, nil
	}
	delete(scopedDebugGrants, apiKeyID)
	return now.Before(grant.ExpiresAt), nil
}

// ListScopedDebugGrants 返回当前未过期的授权快照，按 API Key ID 升序排列。
func ListScopedDebugGrants() []ScopedDebugGrant {
	now := time.Now()
	scopedDebugGrantMu.Lock()
	pruneExpiredScopedDebugGrantsLocked(now)
	grants := make([]ScopedDebugGrant, 0, len(scopedDebugGrants))
	for _, grant := range scopedDebugGrants {
		grants = append(grants, grant)
	}
	scopedDebugGrantMu.Unlock()
	sort.Slice(grants, func(i, j int) bool {
		return grants[i].APIKeyID < grants[j].APIKeyID
	})
	return grants
}

func scopedDebugGrantActive(apiKeyID int) bool {
	if apiKeyID <= 0 {
		return false
	}
	now := time.Now()
	scopedDebugGrantMu.RLock()
	grant, ok := scopedDebugGrants[apiKeyID]
	scopedDebugGrantMu.RUnlock()
	return ok && now.Before(grant.ExpiresAt)
}

func pruneExpiredScopedDebugGrantsLocked(now time.Time) {
	for id, grant := range scopedDebugGrants {
		if !now.Before(grant.ExpiresAt) {
			delete(scopedDebugGrants, id)
		}
	}
}
