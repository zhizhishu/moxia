package op

import (
	"strconv"
	"sync/atomic"

	"github.com/zhizhishu/moxia/internal/model"
)

// ArchivePolicy 是不可变的异步归档侧通道策略快照。配置提交（SettingSetString /
// SettingSetInt / settingRefreshCacheLocked）后发布新指针；请求入口只做一次
// atomic.Pointer.Load，关闭时判空前不构造 DTO、不转换字符串、不复制、不入队、
// 不序列化、不分配 worker/队列、不读取设置、不打新指标。
//
// Generation 只在有效策略（Enabled / LogKeep / UpstreamRequestBody）变化时递增，
// 供后台附件结果回写时核对「授权代次」：请求结束后改开关/失权，迟到的 worker
// 结果不能冒充新授权下的 saved。
type ArchivePolicy struct {
	Enabled             bool
	LogKeep             bool
	UpstreamRequestBody bool
	Generation          uint64
}

var archivePolicy atomic.Pointer[ArchivePolicy]

// ArchivePolicySnapshot 返回当前已发布策略；nil 等价于关闭。零分配、无锁。
func ArchivePolicySnapshot() *ArchivePolicy { return archivePolicy.Load() }

// ArchiveCaptureEnabled 是入口热路径的零分配判空。只读已保存指针，不读设置。
func ArchiveCaptureEnabled() bool {
	p := archivePolicy.Load()
	return p != nil && p.Enabled
}

func settingBoolFromCache(key model.SettingKey) bool {
	raw, ok := settingCache.Get(key)
	if !ok {
		return false
	}
	v, err := strconv.ParseBool(raw)
	return err == nil && v
}

func settingIntNonZeroFromCache(key model.SettingKey) bool {
	raw, ok := settingCache.Get(key)
	if !ok {
		return false
	}
	v, err := strconv.Atoi(raw)
	return err == nil && v != 0
}

// publishArchivePolicyLocked assumes settingWriteMu is held and settingCache has
// already been updated (so readers see one immutable policy matching the saved
// configuration). It never runs on the relay hot path.
func publishArchivePolicyLocked() {
	prev := archivePolicy.Load()
	next := ArchivePolicy{
		LogKeep:             settingBoolFromCache(model.SettingKeyRelayLogKeepEnabled),
		UpstreamRequestBody: settingIntNonZeroFromCache(model.SettingKeyUpstreamRequestBodyLog),
	}
	next.Enabled = settingBoolFromCache(model.SettingKeyArchiveAsyncEnabled) && next.LogKeep
	if prev != nil {
		if prev.Enabled == next.Enabled && prev.LogKeep == next.LogKeep && prev.UpstreamRequestBody == next.UpstreamRequestBody {
			return
		}
		next.Generation = prev.Generation + 1
	} else {
		next.Generation = 1
	}
	archivePolicy.Store(&next)
}
