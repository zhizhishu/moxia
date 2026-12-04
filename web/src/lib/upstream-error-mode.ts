// 上游错误正文模式（upstream_error_body_mode）的窄归一化。
//
// 后端 `internal/model/moxia_brand.go` 的纯函数只做一件事：`octopus_standard` → `moxia_standard`，
// 其它值原样返回（认不认由校验层决定）。读侧 `upstreamErrorBodyMode()` 再把不在白名单里的值
// 落到默认档 `redacted_upstream`。前端这里同样分成两步，一一对应，不做宽泛猜测。
//
// 注意：这只是「给用户看的那句话」的展示模式，不改变状态码透传、错误码或任何上游请求。

export const UPSTREAM_ERROR_BODY_MODES = ['redacted_upstream', 'custom_message', 'moxia_standard'] as const;

export type UpstreamErrorBodyMode = (typeof UPSTREAM_ERROR_BODY_MODES)[number];

/** 旧品牌取值：只在读写边界换成新值，历史数据本身不重写。 */
export const LEGACY_UPSTREAM_ERROR_BODY_MODE = 'octopus_standard';

export const DEFAULT_UPSTREAM_ERROR_BODY_MODE: UpstreamErrorBodyMode = 'redacted_upstream';

/**
 * 对应后端 `NormalizeUpstreamErrorBodyMode`：只把旧写法换成新写法，其它值（包括空串和未知值）
 * 原样返回。写回服务端、比较「是不是同一档」都用它。
 */
export function normalizeLegacyUpstreamErrorBodyMode(raw: string | null | undefined): string {
    const value = (raw ?? '').trim();
    return value === LEGACY_UPSTREAM_ERROR_BODY_MODE ? 'moxia_standard' : value;
}

/**
 * 对应后端读侧 switch：先做上面的归一，再按白名单落到实际生效档（未知值 → 默认档）。
 * 下拉框显示、页面打开时的值都用它。
 */
export function normalizeUpstreamErrorBodyMode(raw: string | null | undefined): UpstreamErrorBodyMode {
    const value = normalizeLegacyUpstreamErrorBodyMode(raw);
    return (UPSTREAM_ERROR_BODY_MODES as readonly string[]).includes(value)
        ? (value as UpstreamErrorBodyMode)
        : DEFAULT_UPSTREAM_ERROR_BODY_MODE;
}
