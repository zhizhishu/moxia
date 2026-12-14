import type { RelayLog, ChannelAttempt } from '@/api/endpoints/log';

export function maskSensitive(value: string, visible: boolean): string {
    if (!value) return '';
    return visible ? value : '••••';
}

export function formatTime(timestamp: number): string {
    const millis = timestamp > 1_000_000_000_000 ? timestamp : timestamp * 1000;
    const date = new Date(millis);
    const now = new Date();
    const sameYear = date.getFullYear() === now.getFullYear();
    const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return date.toLocaleString('zh-CN', {
        year: sameYear ? undefined : 'numeric', month: '2-digit', day: '2-digit',
        hour: '2-digit', minute: '2-digit', second: '2-digit', timeZone, timeZoneName: 'short',
    });
}

/**
 * 耗时（毫秒 → 秒）。只有有限非负数有意义：NaN / undefined / 非有限 / 负数一律给中性
 * 占位「--」，绝不把 `NaNs` 这种字串送上界面（旧行、缺失字段、脏数据都会碰到）。
 * 0 是真实值（没发包的尝试 / 没盖首字章的行），照旧显示 0.00s。
 */
export function formatDuration(ms: number | null | undefined): string {
    if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) return '--';
    return `${(ms / 1000).toFixed(2)}s`;
}

/**
 * 首字时间：只有有限正数才是「测到的首字」。0 = 纯非流式路径从来没盖过首字章，
 * 与缺失/脏数据一样给中性占位，不显示 0.00s（那种行确实没有首字可报）。
 * 逐行卡片的摘要与详情面板共用这一条，避免两处对同一行给出不同结论。
 */
export function formatFirstToken(ms: number | null | undefined): string {
    return typeof ms === 'number' && Number.isFinite(ms) && ms > 0 ? formatDuration(ms) : '--';
}

export function latencyTextColor(ms: number, goodMax: number, warnMax: number): string {
    if (!Number.isFinite(ms) || ms <= 0) return 'text-muted-foreground';
    if (ms <= goodMax) return 'text-emerald-600 dark:text-emerald-400';
    if (ms <= warnMax) return 'text-amber-600 dark:text-amber-400';
    return 'text-destructive';
}

export function formatCacheRate(rate: number | undefined): string {
    return `${((rate ?? 0) * 100).toFixed((rate ?? 0) > 0 && (rate ?? 0) < 0.01 ? 2 : 1)}%`;
}

export function formatTokensSummary(log: RelayLog): string {
    const total = (log.input_tokens ?? 0) + (log.output_tokens ?? 0);
    if (total === 0 && (log.cache_hit_tokens ?? 0) === 0) return 'Tokens: 0';
    const inStr = (log.input_tokens ?? 0).toLocaleString();
    const outStr = (log.output_tokens ?? 0).toLocaleString();
    const cacheTokens = (log.cache_hit_tokens ?? 0).toLocaleString();
    const cacheRate = (log.cache_hit_rate ?? 0) > 0 ? ` · ${formatCacheRate(log.cache_hit_rate)}` : '';
    return `Tokens: ${total.toLocaleString()} (入 ${inStr} / 出 ${outStr} / 缓 ${cacheTokens}${cacheRate})`;
}

export function formatAttemptStatus(status: ChannelAttempt['status'], t: (key: string) => string): string {
    switch (status) {
        case 'success': return t('success');
        case 'failed': return t('failed');
        case 'skipped': return t('skipped');
        case 'circuit_break': return t('circuitBreak');
        default: return String(status).replace(/_/g, ' ');
    }
}

export function attemptStatusBadgeClass(status: ChannelAttempt['status']): string {
    if (status === 'success') return 'bg-primary/15 text-primary';
    if (status === 'failed') return 'bg-destructive/15 text-destructive';
    return 'bg-amber-500/15 text-amber-600 dark:text-amber-400';
}

export const OUTPUT_INCOMPLETE_BADGE_CLASS = 'border-border/60 bg-muted/30 font-normal text-muted-foreground';

export function formatEndpointName(endpoint: string | undefined): string {
    let value = endpoint?.trim() ?? '';
    value = value.replace(/^\/?v1beta\//, '').replace(/^\/?v1\//, '');
    if (/^models\/[^:]+:streamGenerateContent(?:\?|$)/.test(value)) return 'gemini_stream_generate_content';
    if (/^models\/[^:]+:generateContent(?:\?|$)/.test(value)) return 'gemini_generate_content';
    // 日志可能给接口码，也可能只给请求路径。先归一到 humanizeEndpoint 的键。
    value = value.replace(/^(images|videos|chat)\//, '$1_');
    if (/^(gemini|images|videos|model_test)(?:_|$)/.test(value)) return value;
    switch (value) {
        case 'chat':
        case 'chat_completions': return 'chat';
        case 'responses': return 'responses';
        case 'messages': return 'messages';
        case 'embeddings': return 'embeddings';
        default: return value.replace(/_/g, '/');
    }
}

export function ipFamilyLabel(ip: string): string {
    return ip.includes(':') ? 'IPv6' : 'IPv4';
}

export function attemptRouteLabel(a: Pick<ChannelAttempt, 'proxy_used' | 'proxy_scheme' | 'proxy_target'>): string {
    if (!a.proxy_used) return 'direct';
    const parts: string[] = [];
    if (a.proxy_scheme) parts.push(a.proxy_scheme);
    if (a.proxy_target) parts.push(a.proxy_target);
    return parts.length ? `proxy · ${parts.join(' ')}` : 'proxy';
}

export function shouldShowFastServiceTier(value: string | undefined) {
    return value === 'priority' || value === 'fast';
}
