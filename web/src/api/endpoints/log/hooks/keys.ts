import { getViewerScope } from '../../../client';

/**
 * 每个日志缓存键的最后都带当前会话身份（随机 opaque，不是 token）。
 * 默认参数让既有调用点（records.ts / model-facets.ts）不用改签名也自动分域；
 * use-logs.ts 会显式传响应式的 sessionId，换会话后立即换键。
 */
export const logsInfiniteQueryKey = (
    pageSize: number,
    userID?: number,
    apiKeyID?: number,
    endpoint?: string,
    provider?: string,
    model?: string,
    startTime?: number,
    endTime?: number,
    page?: number,
    severity?: string,
    retried?: boolean,
    hideModelTest?: boolean,
    search?: string,
    upstreamModelMismatch?: boolean,
    viewerScope: string = getViewerScope()
) => ['logs', 'infinite', pageSize, userID ?? 0, apiKeyID ?? 0, endpoint ?? '', provider ?? '', model ?? '', startTime ?? 0, endTime ?? 0, page ?? -1, severity ?? '', retried ? 1 : 0, hideModelTest ? 1 : 0, search ?? '', upstreamModelMismatch === undefined ? '' : upstreamModelMismatch ? 1 : 0, viewerScope] as const;

/** queryKey 里「页码」所在的下标（顺序见 logsInfiniteQueryKey 的元素表）。 */
export const LOGS_KEY_PAGE_INDEX = 10;

/**
 * 抽「筛选签名」：日志列表 queryKey 里除页码之外的全部条件。
 * 只用于判断 placeholderData 该不该保留上一份数据 —— 页码变了可以原地换热页，
 * 但筛选一变就必须丢掉旧数据，否则屏幕上摆着的是上一个筛选的结果在冒充当前筛选。
 */
export const logsFilterSignature = (key: readonly unknown[]): string =>
    key.filter((_, index) => index !== LOGS_KEY_PAGE_INDEX).join('\u0000');

export const logCountQueryKey = (
    userID?: number,
    apiKeyID?: number,
    endpoint?: string,
    provider?: string,
    model?: string,
    startTime?: number,
    endTime?: number,
    retried?: boolean,
    hideModelTest?: boolean,
    search?: string,
    upstreamModelMismatch?: boolean,
    requestSource?: 'mcp',
    viewerScope: string = getViewerScope()
) => ['logs', 'count', userID ?? 0, apiKeyID ?? 0, endpoint ?? '', provider ?? '', model ?? '', startTime ?? 0, endTime ?? 0, retried ? 1 : 0, hideModelTest ? 1 : 0, search ?? '', upstreamModelMismatch === undefined ? '' : upstreamModelMismatch ? 1 : 0, requestSource ?? '', viewerScope] as const;

/**
 * 模型候选查询的「作用域」部分（除搜索词之外的全部条件）：
 * - 不含 model：候选不能因为「已选模型」而收缩，否则选完一次就只剩自己；
 * - 登录身份（角色 + 认证用户 id）必须在内：管理员载荷带 request/actual 双列细分，
 *   普通用户没有，两者绝不能共用缓存；token 等凭据绝不进 key；
 * - 前缀沿用 'logs'：useClearLogs / useLogCleanupNow 的 ['logs'] 失效会连带清掉候选。
 */
export const logModelFacetsScopeQueryKey = (
    role: 'admin' | 'user',
    authUserID: number,
    userID?: number,
    apiKeyID?: number,
    endpoint?: string,
    provider?: string,
    startTime?: number,
    endTime?: number,
    severity?: string,
    retried?: boolean,
    hideModelTest?: boolean,
    search?: string,
    upstreamModelMismatch?: boolean,
    limit?: number,
    requestSource?: 'mcp',
    viewerScope: string = getViewerScope()
) => ['logs', 'model-facets', role, authUserID, userID ?? 0, apiKeyID ?? 0, endpoint ?? '', provider ?? '', startTime ?? 0, endTime ?? 0, severity ?? '', retried ? 1 : 0, hideModelTest ? 1 : 0, search ?? '', upstreamModelMismatch === undefined ? '' : upstreamModelMismatch ? 1 : 0, limit ?? 0, requestSource ?? '', viewerScope] as const;

/** 完整 key = 作用域 + 已防抖搜索词。 */
export const logModelFacetsQueryKey = (scope: readonly unknown[], q: string) => [...scope, q] as const;

export const LOG_STREAM_RECONNECT_BASE_MS = 1000;
export const LOG_STREAM_RECONNECT_MAX_MS = 15000;
