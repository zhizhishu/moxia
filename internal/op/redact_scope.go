package op

// 脱敏范围（redact_scope 设置）：从「每个渠道自己开 redact_enabled」升级成
// 「方案 × 渠道」矩阵，但旧口径必须原样保留 ——
//   - 设置值为空（出厂默认）或存进去的值坏掉时，运行时按渠道自己的 redact_enabled 判
//     （100% 旧行为）；
//   - 只有管理员显式保存过矩阵之后，才按矩阵判：矩阵里没命中的目标不脱敏。
//
// 范围口径与审查范围共用 internal/policyscope（同一套 off/global/channels、同一套
// 包含并集与负规则），别在这里另写一份判定。

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/policyscope"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// RedactScopeView 是管理端读写回来的脱敏范围：六个范围字段平铺（内嵌 struct 没有
// json tag，encoding/json 会把它的字段展平进同一个对象），外加一个「这份范围是从旧口径
// 推导出来的」标记，前端据此提示「当前按渠道设置生效，保存后改为按方案 × 渠道」。
// 六个切片永远是 []（不是 null），前端可以直接遍历。
type RedactScopeView struct {
	policyscope.Scope
	LegacyDerived bool `json:"legacy_derived"`
}

// RedactScopeGet 读当前生效的脱敏范围。
//
// 设置值非空且能解析 + 归一 -> 就是它（LegacyDerived=false）。空值 / 读不到 / 解析失败
// -> 按旧口径推导：已开通脱敏（channel.RedactEnabled）的渠道清单，一条都没有就是 off。
// 只有渠道清单本身读失败才回错误：否则前端会看到一份假的「什么都没开」。
func RedactScopeGet(ctx context.Context) (RedactScopeView, error) {
	raw, err := SettingGetString(model.SettingKeyRedactScope)
	if err == nil {
		if scope, decodeErr := decodeRedactScope(raw); decodeErr == nil {
			return RedactScopeView{Scope: scope}, nil
		}
	}
	return legacyRedactScopeView(ctx)
}

// RedactScopeSave 校验并保存一份范围。空串不在写路径上：管理员保存必须是明确的一档。
// 归一失败时返回包装了 policyscope.ErrInvalidScope 的错误（handler 用 errors.Is 映射 400），
// 设置值一个字节都不动。
func RedactScopeSave(ctx context.Context, in policyscope.Scope) (RedactScopeView, error) {
	scope := in
	if err := scope.Normalize(); err != nil {
		return RedactScopeView{}, fmt.Errorf("redact scope: %w", policyscope.ErrInvalidScope)
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		return RedactScopeView{}, fmt.Errorf("marshal redact scope: %w", err)
	}
	if err := SettingSetString(model.SettingKeyRedactScope, string(raw)); err != nil {
		return RedactScopeView{}, err
	}
	return RedactScopeView{Scope: scope}, nil
}

// RedactScopeMatch 是转发热路（每个尝试一次）的唯一判据：这个「方案 × 渠道」要不要脱敏。
//
// channelLegacyEnabled 是渠道自己的 redact_enabled。设置值为空（默认）、读不到、或存进去的
// 值坏掉时一律按它判：这是 100% 的旧行为，也保证「坏 JSON 绝不关掉已开通渠道的保护」
// （fail-closed）。只有管理员显式保存过矩阵之后，才按矩阵判。
func RedactScopeMatch(planID, channelID int, channelLegacyEnabled bool) bool {
	raw, err := SettingGetString(model.SettingKeyRedactScope)
	if err != nil || strings.TrimSpace(raw) == "" {
		return channelLegacyEnabled
	}
	entry := redactScopeParsed.Load()
	if entry == nil || entry.raw != raw {
		scope, decodeErr := decodeRedactScope(raw)
		entry = &redactScopeEntry{raw: raw, ok: decodeErr == nil}
		if decodeErr != nil {
			warnRedactScopeBadValue(raw, decodeErr)
		} else {
			entry.scope = scope.Compile()
		}
		redactScopeParsed.Store(entry)
	}
	if !entry.ok {
		return channelLegacyEnabled
	}
	return entry.scope.Allows(planID, channelID)
}

// redactScopeEntry 是「存储值 -> 解析结果」的一格缓存：热路每次尝试都会问，只有设置值真的
// 变了才重新 json.Unmarshal。ok=false 表示这份值坏掉，调用方回退旧口径。
type redactScopeEntry struct {
	raw   string
	scope policyscope.CompiledScope
	ok    bool
}

var redactScopeParsed atomic.Pointer[redactScopeEntry]

var (
	redactScopeWarnMu  sync.Mutex
	redactScopeWarnRaw string
)

// warnRedactScopeBadValue 同一条坏值只告警一次：热路上重复刷日志既没用，又会把真正的
// 告警淹掉。不打印设置值本体（可能很长），只说长度与原因。
func warnRedactScopeBadValue(raw string, cause error) {
	redactScopeWarnMu.Lock()
	duplicate := redactScopeWarnRaw == raw
	if !duplicate {
		redactScopeWarnRaw = raw
	}
	redactScopeWarnMu.Unlock()
	if duplicate {
		return
	}
	log.Warnf("redact scope setting is unreadable (%v), falling back to per-channel redaction for the %d-byte stored value", cause, len(raw))
}

// legacyRedactScopeView 复刻旧口径：脱敏只看渠道自己的 redact_enabled，所以「生效范围」
// 就是那批已开通渠道的清单（升序，前端可以直接比对）。一条都没有 = off。
func legacyRedactScopeView(ctx context.Context) (RedactScopeView, error) {
	channels, err := ChannelList(ctx)
	if err != nil {
		return RedactScopeView{}, fmt.Errorf("read channels for the legacy redact scope: %w", err)
	}
	ids := make([]int, 0, len(channels))
	for i := range channels {
		if channels[i].RedactEnabled {
			ids = append(ids, channels[i].ID)
		}
	}
	sort.Ints(ids)
	scope := policyscope.Scope{Scope: policyscope.ScopeOff}
	if len(ids) > 0 {
		scope.Scope = policyscope.ScopeChannels
		scope.ChannelIDs = ids
	}
	if err := scope.Normalize(); err != nil {
		return RedactScopeView{}, fmt.Errorf("normalize the legacy redact scope: %w", err)
	}
	return RedactScopeView{Scope: scope, LegacyDerived: true}, nil
}

// decodeRedactScope 解析并归一存储里的范围 JSON。空值也算失败：空 = 还没有矩阵，走旧口径。
func decodeRedactScope(raw string) (policyscope.Scope, error) {
	scope := policyscope.Scope{}
	if strings.TrimSpace(raw) == "" {
		return scope, fmt.Errorf("redact scope setting is empty")
	}
	if err := json.Unmarshal([]byte(raw), &scope); err != nil {
		return scope, err
	}
	if err := scope.Normalize(); err != nil {
		return scope, err
	}
	return scope, nil
}
