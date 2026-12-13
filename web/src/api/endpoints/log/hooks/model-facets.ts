import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useEffect, useMemo, useState } from 'react';

import { apiClient } from '../client';
import { appendOptionalParam, modelMatchesProvider, providerTaxonomyIds } from './filters';
import { logModelFacetsQueryKey, logModelFacetsScopeQueryKey } from './keys';
import type { RelayLogModelFacetItem, RelayLogModelFacetsResponse, UseLogModelFacetsParams } from './types';
import { useAuthStore } from './user';

/** 后端 limit 默认 50；前端显式传同一个值，两端口径只写一处。 */
export const LOG_MODEL_FACETS_LIMIT = 50;
/** 搜索词防抖（毫秒）：候选查询很轻，比列表搜索的 300ms 更快跟手。 */
export const LOG_MODEL_FACETS_DEBOUNCE_MS = 220;
/** 候选可用期（毫秒）：15 秒内重复开合下拉不再打服务端。 */
export const LOG_MODEL_FACETS_STALE_MS = 15_000;

/** 没有候选时的固定空数组：引用稳定，调用方的 useMemo 不会每帧重算。 */
const EMPTY_FACET_ITEMS: readonly RelayLogModelFacetItem[] = [];

function useDebouncedText(value: string, delayMs: number): string {
    const [debounced, setDebounced] = useState(value);
    useEffect(() => {
        const timer = setTimeout(() => setDebounced(value), delayMs);
        return () => clearTimeout(timer);
    }, [value, delayMs]);
    return debounced;
}

/**
 * 搜索关键字：把模型命中的厂商 id 拼进去，让「搜 anthropic 也能找到 claude-*」。
 * 口径直接复用日志筛选的同一张 taxonomy 表（filters.ts），不另建第二份前缀表。
 */
export function modelFacetSearchKeywords(model: string): string {
    return providerTaxonomyIds.filter((provider) => modelMatchesProvider(model, provider)).join(' ');
}

/**
 * 把「用户输入的免费词恰好就是一个厂商 taxonomy id」认出来（anthropic / openai / cohere / microsoft …）。
 * 返回 null = 这是普通的模型名子串搜索。
 * 为什么要单独认：后端 q 只按模型名子串匹配，直接发 q=anthropic 一个模型都搜不到；
 * 而发 provider=anthropic 就是「这个厂商的模型」，这正是用户输厂商名时想要的结果。
 */
export function matchProviderKeyword(query: string): string | null {
    const term = query.trim().toLowerCase();
    if (!term) return null;
    return providerTaxonomyIds.find((provider) => provider === term) ?? null;
}

/**
 * 一份候选记着自己是在哪个作用域 / 哪个搜索词下拿到的。
 * 调用方据此判断「这份候选能不能当当前口径用」：keepPreviousData 留住的占位数据不会冒充当前统计。
 */
interface ModelFacetsSnapshot {
    payload: RelayLogModelFacetsResponse | null;
    scope: string;
    q: string;
}

/**
 * 模型候选（GET /api/v1/log/model-facets）。只负责取数，不决定怎么显示：
 * - enabled 只认布尔 true：下拉没打开就不发请求；
 * - queryKey 含登录身份（角色 + 认证用户 id）+ 全套筛选（绝不含 model，也绝不含 token）；
 * - keepPreviousData：换搜索词时先留住上一份候选，下拉不整块闪空；
 * - 但旧作用域的候选一律不外泄：作用域一变就返回空列表，调用方只能拿 selected/全部模型自己补。
 */
export function useLogModelFacets(params: UseLogModelFacetsParams = {}, enabled = false) {
    // 登录身份进 key：同一浏览器换账号后缓存必须分开（管理员载荷带 request/actual 细分，普通用户没有）。
    // 选择器只取基础类型，避免整对象订阅带来的重渲染；token 之类凭据不参与 key。
    const authRole = useAuthStore((state) => (state.user?.role === 'admin' ? 'admin' : 'user'));
    const authUserID = useAuthStore((state) => state.user?.id ?? 0);
    const limit = params.limit ?? LOG_MODEL_FACETS_LIMIT;
    const debouncedQ = useDebouncedText((params.q ?? '').trim(), LOG_MODEL_FACETS_DEBOUNCE_MS);
    // 厂商关键字适配（只改请求，不改用户状态）：
    // - 用户没选厂商：用词里的厂商 id 当 provider，q 不发；
    // - 已选厂商恰好就是这个 id：同一个请求，q 不发；
    // - 已选厂商是另一个：仍旧按已选厂商查（不改用户选择），q 不发，
    //   候选列表由调用方用同一个词在本地筛（见 use-log-page-state 的 suppressByProvider）。
    const providerKeyword = matchProviderKeyword(debouncedQ);
    const requestProvider = params.provider || providerKeyword || undefined;
    const requestQ = providerKeyword ? '' : debouncedQ;
    const scopeKey = useMemo(
        () => logModelFacetsScopeQueryKey(
            authRole, authUserID, params.userID, params.apiKeyID, params.endpoint, params.provider,
            params.startTime, params.endTime, params.severity, params.retried, params.hideModelTest,
            params.search, params.upstreamModelMismatch, limit, params.requestSource
        ),
        [authRole, authUserID, params.apiKeyID, params.endpoint, params.endTime, params.hideModelTest,
            params.provider, params.requestSource, params.retried, params.search, params.severity, params.startTime,
            params.upstreamModelMismatch, params.userID, limit]
    );
    // 作用域的字符串签名：和快照里记着的比较，判断「手上这份候选还是不是当前口径」。
    const scopeSignature = useMemo(() => JSON.stringify(scopeKey), [scopeKey]);
    const queryKey = useMemo(() => logModelFacetsQueryKey(scopeKey, debouncedQ), [debouncedQ, scopeKey]);
    const query = useQuery({
        enabled: enabled === true,
        queryKey,
        queryFn: async (): Promise<ModelFacetsSnapshot> => {
            const search = new URLSearchParams();
            // 参数与 /log/count 同一套（绝不含 model）：候选是当前筛选口径下的统计，不是二次筛选。
            appendOptionalParam(search, 'start_time', params.startTime);
            appendOptionalParam(search, 'end_time', params.endTime);
            appendOptionalParam(search, 'user_id', params.userID);
            appendOptionalParam(search, 'api_key_id', params.apiKeyID);
            appendOptionalParam(search, 'request_source', params.requestSource);
            appendOptionalParam(search, 'endpoint', params.endpoint);
            appendOptionalParam(search, 'provider', requestProvider);
            appendOptionalParam(search, 'severity', params.severity);
            appendOptionalParam(search, 'search', params.search);
            if (params.retried) search.set('retried', '1');
            if (params.hideModelTest) search.set('hide_model_test', '1');
            if (params.upstreamModelMismatch === true) search.set('upstream_model_mismatch', '1');
            if (params.upstreamModelMismatch === false) search.set('upstream_model_mismatch', '0');
            appendOptionalParam(search, 'q', requestQ);
            search.set('limit', String(limit));
            const payload = await apiClient.get<RelayLogModelFacetsResponse | null>(`/api/v1/log/model-facets?${search.toString()}`);
            return { payload: payload ?? null, scope: scopeSignature, q: debouncedQ };
        },
        // 换 q / 换筛选先留住上一份候选；调用方按 scopeMatched/queryMatched 决定能不能显示。
        placeholderData: keepPreviousData,
        staleTime: LOG_MODEL_FACETS_STALE_MS,
    });
    const snapshot = query.data ?? null;
    const scopeMatched = snapshot !== null && snapshot.scope === scopeSignature;
    const queryMatched = scopeMatched && snapshot !== null && snapshot.q === debouncedQ;
    const payload = scopeMatched && snapshot ? snapshot.payload : null;
    return {
        /** 当前作用域的候选（旧作用域的候选不上浮；同一作用域换搜索词时保留上一份名字）。 */
        items: payload?.items ?? EMPTY_FACET_ITEMS,
        /** 还有更多没返回的候选；只在当前搜索词的结果上成立，避免拿旧口径说「还有更多」。 */
        hasMore: queryMatched && payload?.has_more === true,
        source: queryMatched ? payload?.source : undefined,
        asOf: queryMatched ? payload?.as_of ?? 0 : 0,
        /** 整词命中厂商 taxonomy id 时的那个 id（此时请求改用 provider 过滤、不带 q）；普通模型名搜索为 null。 */
        providerKeyword,
        /** true=手上这份候选就是当前作用域（时间/角色/用户/Key/端点/厂商/状态/回显/搜索）。 */
        scopeMatched,
        /** 当前作用域的字符串签名（含登录身份，不含 model / 不含 q）：调用方拿它给「实时新增」这类旁支数据对口径。 */
        scopeSignature,
        /** true=手上这份候选还是当前（已防抖）搜索词的结果。false=正在为新词重取。 */
        queryMatched,
        isPlaceholderData: query.isPlaceholderData,
        isFetching: query.isFetching,
        isError: query.isError,
        error: query.error,
        refetch: query.refetch,
    };
}
