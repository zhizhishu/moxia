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
    upstreamModelMismatch?: boolean
) => ['logs', 'infinite', pageSize, userID ?? 0, apiKeyID ?? 0, endpoint ?? '', provider ?? '', model ?? '', startTime ?? 0, endTime ?? 0, page ?? -1, severity ?? '', retried ? 1 : 0, hideModelTest ? 1 : 0, search ?? '', upstreamModelMismatch === undefined ? '' : upstreamModelMismatch ? 1 : 0] as const;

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
    upstreamModelMismatch?: boolean
) => ['logs', 'count', userID ?? 0, apiKeyID ?? 0, endpoint ?? '', provider ?? '', model ?? '', startTime ?? 0, endTime ?? 0, retried ? 1 : 0, hideModelTest ? 1 : 0, search ?? '', upstreamModelMismatch === undefined ? '' : upstreamModelMismatch ? 1 : 0] as const;
export const LOG_STREAM_RECONNECT_BASE_MS = 1000;
export const LOG_STREAM_RECONNECT_MAX_MS = 15000;
