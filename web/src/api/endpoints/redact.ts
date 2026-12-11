import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';
// 范围形状与归一只有一个来源（common/policy-scope）：这里用相对路径，测试装载器与下面的 hooks 同口径。
import { normalizePolicyScope, type PolicyScope } from '../../components/common/policy-scope/scope-logic';

/** 脱敏实证统计的时间窗（后端 range 参数逐字一致）。 */
export type RedactRange = '24h' | '7d' | '30d';

/** 七个检测器的字母表与后端 RedactFlagLetters = "HPSIBEG" 同序。 */
export type RedactDetectorLetter = 'H' | 'P' | 'S' | 'I' | 'B' | 'E' | 'G';

export interface RedactDetectorStat {
    detector: RedactDetectorLetter;
    hits: number;
}

/** 单渠道实证：scans=扫描次数，hits=命中事件数，restored=成功回填还原数，failed=拦截失败数。 */
export interface RedactChannelStat {
    channel_id: number;
    channel_name: string;
    scans: number;
    hits: number;
    restored: number;
    failed: number;
    /** Unix 秒；0 = 窗口内没有命中。 */
    last_hit_at: number;
}

/** GET /api/v1/redact/stats 的响应：detectors 恒为 HPSIBEG 七项，channels 覆盖有记录的渠道。 */
export interface RedactStats {
    range: RedactRange;
    /** Unix 秒：统计窗口起点。 */
    since: number;
    /** 片段留存天数；0 = 只记统计不存原文。 */
    keep_days: number;
    scans: number;
    hits: number;
    restored: number;
    failed: number;
    clean: number;
    hit_rate: number;
    hit_values: number;
    restored_values: number;
    detectors: RedactDetectorStat[];
    channels: RedactChannelStat[];
}

/** 单条实证的结果：clean=无命中，redacted=已脱敏，restored=已脱敏并还原，failed=拦截失败。 */
export type RedactOutcome = 'clean' | 'redacted' | 'restored' | 'failed';

/** 实证流筛选的三档：全部 / 仅命中（redacted+restored）/ 失败。 */
export type RedactOutcomeFilter = 'all' | 'hit' | 'failed';

export interface RedactSnippet {
    detector: string;
    /** 发给网关的原文（管理员内部实审用）。 */
    before: string;
    /** 发往上游的占位符。 */
    after: string;
    /** 发往上游文本里以占位符为中心的短上下文。 */
    context: string;
    /** 仅当 === true 时显示「原文仍在上游请求中」警示。 */
    raw_in_upstream?: boolean;
}

export interface RedactEvent {
    id: number;
    /** Unix 秒。 */
    created_at: number;
    channel_id: number;
    channel_name: string;
    user_id?: number;
    api_key_id?: number;
    request_model: string;
    outcome: RedactOutcome;
    hit_count: number;
    restored_count: number;
    detectors: string[];
    snippets: RedactSnippet[];
    error_msg?: string;
}

export interface RedactEventFilter {
    outcome: RedactOutcomeFilter;
    /** 0/缺省 = 全部渠道。 */
    channelId?: number;
    /** 单字母检测器；缺省 = 全部。 */
    detector?: string;
    /** 每页条数，缺省 50。 */
    limit?: number;
    /** 向后翻页游标（比该 id 更早的记录）。 */
    beforeId?: number;
}

export interface RedactEventsPage {
    items: RedactEvent[];
    keep_days: number;
    has_more: boolean;
}

export const DEFAULT_REDACT_EVENT_LIMIT = 50;

export function buildRedactStatsParams(range: RedactRange): Record<string, string> {
    return { range };
}

/** 只输出后端认识的参数；空渠道 / 空检测器 / 非法游标一律省略，避免 `undefined` 被拼进 URL。 */
export function buildRedactEventsParams(filter: RedactEventFilter): Record<string, string | number> {
    const limit = filter.limit && filter.limit > 0 ? filter.limit : DEFAULT_REDACT_EVENT_LIMIT;
    const params: Record<string, string | number> = { limit, outcome: filter.outcome };
    if (filter.channelId && filter.channelId > 0) params.channel_id = filter.channelId;
    if (filter.detector) params.detector = filter.detector;
    if (filter.beforeId && filter.beforeId > 0) params.before_id = filter.beforeId;
    return params;
}

/** 与 apiClient 相同的序列化口径（URLSearchParams），便于单测直接核对查询串。 */
export function buildRedactEventsQuery(filter: RedactEventFilter): string {
    return new URLSearchParams(
        Object.entries(buildRedactEventsParams(filter)).map(([key, value]) => [key, String(value)])
    ).toString();
}

/** 实证流的完整路径：查询串由同一纯函数生成，测试与实际请求不会分叉。 */
export function redactEventsPath(filter: RedactEventFilter): string {
    return `/api/v1/redact/events?${buildRedactEventsQuery(filter)}`;
}

/** 下一页游标 = 本页最后一条的 id；has_more 为假或空页就到底了。 */
export function nextRedactEventCursor(page: RedactEventsPage | undefined): number | undefined {
    if (!page?.has_more || page.items.length === 0) return undefined;
    return page.items[page.items.length - 1].id;
}

/** 脱敏保护范围：共享 PolicyScope 的七个键 + 「后端从旧版按渠道开关推出来」的标记。 */
export type RedactScope = PolicyScope & { legacy_derived?: boolean };

/**
 * 任意来源 → 规范脱敏范围：七个键走共享归一（未知模式 off、非法 ID/pair 丢掉），
 * legacy_derived 只认严格的 true——后端没给或给了脏值都等于「这是显式范围」。
 */
export function normalizeRedactScope(raw: unknown): RedactScope {
    const record = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
    const scope = normalizePolicyScope(record);
    return record.legacy_derived === true ? { ...scope, legacy_derived: true } : scope;
}

export function useRedactStats(range: RedactRange) {
    return useQuery({
        queryKey: ['redact', 'stats', range],
        queryFn: () => apiClient.get<RedactStats>('/api/v1/redact/stats', buildRedactStatsParams(range)),
        refetchInterval: 30000,
    });
}

export function useRedactEvents(filter: RedactEventFilter) {
    return useInfiniteQuery({
        queryKey: ['redact', 'events', filter],
        initialPageParam: 0,
        queryFn: ({ pageParam }) =>
            apiClient.get<RedactEventsPage>(redactEventsPath({
                ...filter,
                beforeId: pageParam > 0 ? pageParam : undefined,
            })),
        getNextPageParam: (lastPage) => nextRedactEventCursor(lastPage),
        // 只看第一页时保持原来的 30s 轮询；用户翻了历史就不再整段重取。
        refetchInterval: (query) => ((query.state.data?.pages.length ?? 0) <= 1 ? 30000 : false),
    });
}

function invalidateRedactTelemetry(queryClient: ReturnType<typeof useQueryClient>) {
    queryClient.invalidateQueries({ queryKey: ['redact', 'stats'] });
    queryClient.invalidateQueries({ queryKey: ['redact', 'events'] });
}

/** 清空实证记录（原文片段与统计一起删）。 */
export function useClearRedactEvents() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiClient.post<{ deleted: number }>('/api/v1/redact/events/clear', {}),
        onSuccess: () => {
            // 清空后分页也要回到第一页：reset 会丢掉已经累积的 before_id 页。
            queryClient.resetQueries({ queryKey: ['redact', 'events'] });
            queryClient.invalidateQueries({ queryKey: ['redact', 'stats'] });
        },
        onError: (error) => {
            logger.error('清空脱敏实证记录失败:', error);
        },
    });
}

/**
 * GET /api/v1/redact/scope：已保存的保护范围。
 * legacy_derived = 还没存过范围，后端是按旧版每渠道 redact_enabled 推出来的。
 */
export function useRedactScope(enabled = true) {
    return useQuery({
        queryKey: ['redact', 'scope'],
        queryFn: () => apiClient.get<RedactScope>('/api/v1/redact/scope'),
        select: normalizeRedactScope,
        enabled,
    });
}

/** 保存保护范围：POST 归一后的七个范围键，成功后把服务端确认值写回同一份缓存。 */
export function useSaveRedactScope() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (scope: PolicyScope) =>
            apiClient.post<RedactScope>('/api/v1/redact/scope', normalizePolicyScope(scope)),
        onSuccess: (saved) => {
            queryClient.setQueryData<RedactScope>(['redact', 'scope'], normalizeRedactScope(saved));
            // 显式范围一落库，旧版渠道开关就不再是脱敏入参：红队预览里的脱敏结论要重取。
            queryClient.invalidateQueries({ queryKey: ['redteam-lab', 'policy-preview'] });
        },
        onError: (error) => {
            logger.error('保存脱敏保护范围失败:', error);
        },
    });
}

/** 调整片段留存天数（0..90；0 = 只记统计不存原文）。 */
export function useUpdateRedactRetention() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (keepDays: number) =>
            apiClient.post<{ keep_days: number }>('/api/v1/redact/retention', { keep_days: keepDays }),
        onSuccess: (data) => {
            // 先把服务端确认值写回所有统计查询，再 invalidate；否则 refetch 回来前会闪回旧值。
            queryClient.setQueriesData<RedactStats>({ queryKey: ['redact', 'stats'] }, (previous) =>
                previous ? { ...previous, keep_days: data.keep_days } : previous,
            );
            invalidateRedactTelemetry(queryClient);
            // 这个值同时是设置键：老库回退读它，后端写入后要跟着刷新。
            queryClient.invalidateQueries({ queryKey: ['settings', 'list'] });
        },
        onError: (error) => {
            logger.error('保存脱敏实证留存失败:', error);
        },
    });
}
