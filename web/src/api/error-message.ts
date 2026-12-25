/**
 * 把后端已知的「英文机器错误」翻成用户能照着做的中文提示。
 *
 * 这一层只做展示文案映射，不改请求/响应契约：未知错误原样返回，调用方
 * 仍然能拿到后端原文（排障、上报都用得上）。本文件刻意不 import
 * api/client 或 auth-store，避免 error helper -> client -> auth-store 的环。
 */

interface KnownApiError {
    /** 与后端原文做大小写无关的包含匹配（sanitize 后的 HTML 摘要也能命中）。 */
    match: string;
    message: string;
}

const KNOWN_API_ERRORS: readonly KnownApiError[] = [
    { match: 'channel_ids is required', message: '渠道列表没有提交成功，请刷新重试' },
    { match: 'channel_revision_conflict', message: '渠道已被其他操作修改，草稿已保留；请取消后重新打开编辑再保存' },
    { match: 'expected_revision is required', message: '缺少渠道版本信息，请刷新页面后重试' },
    { match: 'record not found', message: '目标记录已不存在，请刷新页面' },
    { match: 'invalid access plan member channels', message: '勾选的渠道里有已被删除的，请重新选择' },
    { match: 'api key not found', message: '找不到这把 Key，可能已被删除' },
    { match: 'request control unavailable', message: '无法执行控制操作：请求状态已变化或已开始返回内容，请刷新列表确认' },
    { match: 'intervention not found', message: '这条救援已处理或已结束，请刷新列表' },
    { match: 'import was committed but cache refresh failed', message: '数据已导入，但未能刷新缓存。请先重启服务并确认结果，不要直接重试' },
    { match: 'invalid parameter', message: '请求参数格式有误，请检查填写内容' },
    { match: 'invalid json format', message: '请求参数格式有误，请检查填写内容' },
];

const DEFAULT_API_ERROR_MESSAGE = '操作失败，请稍后重试';

/**
 * 已知后端错误 -> 可执行中文提示；未知错误原样返回（不做 trim/截断）。
 */
export function localizeKnownApiError(raw: string): string {
    if (typeof raw !== 'string' || raw.length === 0) return raw;
    const haystack = raw.toLowerCase();
    const known = KNOWN_API_ERRORS.find((entry) => haystack.includes(entry.match));
    return known ? known.message : raw;
}

/**
 * 从任意抛出物里取一条能展示的文案。
 *
 * - 字符串 / Error / { message } 对象：保留后端原文并做已知错误本地化；
 * - 认不出或消息为空：返回 fallback（页面兜底文案）。
 */
export function getApiErrorMessage(error: unknown, fallback: string = DEFAULT_API_ERROR_MESSAGE): string {
    if (typeof error === 'string') {
        return error.trim() ? localizeKnownApiError(error) : fallback;
    }
    if (error && typeof error === 'object') {
        const message = (error as { message?: unknown }).message;
        if (typeof message === 'string' && message.trim()) {
            return localizeKnownApiError(message);
        }
    }
    return fallback;
}
