// 上游错误正文模式（upstream_error_body_mode）的窄归一化。
//
// 只认下面白名单里的取值；空串、未知值一律落到默认档 `unified`。
//
// 注意：这只是「给用户看的那句话」的展示模式，不改变状态码透传、错误码或任何上游请求。

export const UPSTREAM_ERROR_BODY_MODES = ['unified', 'redacted_upstream', 'custom_message', 'moxia_standard'] as const;

export type UpstreamErrorBodyMode = (typeof UPSTREAM_ERROR_BODY_MODES)[number];

// 新默认档：上游类失败一律 503 + service_unavailable（Anthropic 侧 overloaded_error），
// 客户端自己的错误照实返回。旧三档保留，一旦选中行为不变。
export const DEFAULT_UPSTREAM_ERROR_BODY_MODE: UpstreamErrorBodyMode = 'unified';

/**
 * 白名单判定，再按白名单落到实际生效档（未知值 → 默认档）。
 * 下拉框显示、页面打开时的值、写回服务端都用它。
 */
export function normalizeUpstreamErrorBodyMode(raw: string | null | undefined): UpstreamErrorBodyMode {
    const value = (raw ?? '').trim();
    return (UPSTREAM_ERROR_BODY_MODES as readonly string[]).includes(value)
        ? (value as UpstreamErrorBodyMode)
        : DEFAULT_UPSTREAM_ERROR_BODY_MODE;
}
