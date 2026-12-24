import type { RelayLog } from './types';
import { getRelayLogSeverity } from './severity';
export function appendOptionalParam(query: URLSearchParams, key: string, value?: number | string) {
    if (value === undefined || value === null || value === '') return;
    query.set(key, String(value));
}

export function logMatchesTimeRange(log: RelayLog, startTime?: number, endTime?: number) {
    if (startTime === undefined || endTime === undefined) return true;
    return log.time >= startTime && log.time <= endTime;
}

// Provider taxonomy matching prefixes on frontend (mirrors internal/op/log.go ProviderTaxonomyPrefixes)
const PROVIDER_TAXONOMY_PREFIXES: Record<string, string[]> = {
    openai: ['gpt', 'o1', 'o3', 'o4', 'chatgpt', 'text-embedding', 'dall-e', 'whisper', 'tts'],
    anthropic: ['claude'],
    google: ['gemini', 'gemma', 'palm'],
    deepseek: ['deepseek'],
    xai: ['grok'],
    alibaba: ['qwen', 'qwq', 'wanx'],
    zhipuai: ['glm', 'chatglm', 'zhipu', 'z-ai', 'ox-', 'ox_', 'oxalpha', 'niulai'],
    minimax: ['minimax', 'abab'],
    moonshotai: ['moonshot', 'kimi'],
    mistral: ['mistral', 'mixtral', 'codestral', 'pixtral'],
    meta: ['llama', 'meta-llama', 'muse'],
    bytedance: ['doubao', 'skylark'],
    baidu: ['ernie', 'wenxin'],
    tencent: ['hunyuan'],
    cohere: ['cohere', 'command'],
    microsoft: ['phi-', 'wizardlm'],
};

/** taxonomy 的厂商 id 列表（顺序即上表顺序）。只读导出，供「按厂商搜模型」这类派生用，不改变匹配行为。 */
export const providerTaxonomyIds: readonly string[] = Object.keys(PROVIDER_TAXONOMY_PREFIXES);

export function normalizeModelTaxonomy(name: string): { pathProvider: string; baseModel: string } {
    const lower = (name || '').trim().toLowerCase();
    if (!lower) return { pathProvider: '', baseModel: '' };
    const slashIdx = lower.lastIndexOf('/');
    if (slashIdx >= 0) {
        return {
            pathProvider: lower.slice(0, slashIdx),
            baseModel: slashIdx + 1 < lower.length ? lower.slice(slashIdx + 1) : '',
        };
    }
    return { pathProvider: '', baseModel: lower };
}

export function modelMatchesProvider(modelName: string, provider: string): boolean {
    const p = provider.trim().toLowerCase();
    if (!p) return false;
    const prefixes = PROVIDER_TAXONOMY_PREFIXES[p];
    if (!prefixes) return false;
    const { pathProvider, baseModel } = normalizeModelTaxonomy(modelName);
    if (!pathProvider && !baseModel) return false;

    // 1. Path provider prefix check (e.g. "openai/gpt-4" -> OpenAI)
    if (pathProvider) {
        if (pathProvider === p || pathProvider.endsWith(`/${p}`) || pathProvider.startsWith(`${p}-`) || pathProvider.startsWith(`${p}_`)) {
            return true;
        }
        if (p === 'meta' && (pathProvider === 'meta-llama' || pathProvider.startsWith('meta-'))) {
            return true;
        }
    }

    // 2. Basename prefix check
    return prefixes.some((prefix) => baseModel.startsWith(prefix));
}

export function logMatchesLiveFilters(
    log: RelayLog,
    options: { requestSource?: 'mcp'; endpoint?: string; provider?: string; model?: string; severity?: string; search?: string; retried?: boolean; hideModelTest?: boolean; upstreamModelMismatch?: boolean }
) {
    if (options.requestSource && log.request_source !== options.requestSource) return false;
    if (options.endpoint) {
        const stored = log.request_endpoint?.trim() ?? '';
        if (stored !== options.endpoint && !stored.startsWith(`${options.endpoint}_`)) {
            return false;
        }
    }
    if (options.model) {
        const target = options.model.trim().toLowerCase();
        const req = (log.request_model_name ?? '').trim().toLowerCase();
        const act = (log.actual_model_name ?? '').trim().toLowerCase();
        if (req !== target && act !== target) {
            return false;
        }
    }
    if (options.provider) {
        const req = log.request_model_name ?? '';
        const act = log.actual_model_name ?? '';
        if (!modelMatchesProvider(act, options.provider) && !modelMatchesProvider(req, options.provider)) {
            return false;
        }
    }
    if (options.severity && getRelayLogSeverity(log) !== options.severity) return false;
    if (options.retried) {
        const attemptCount = log.total_attempts ?? log.attempts?.length ?? 0;
        if (attemptCount <= 1) return false;
    }
    if (options.hideModelTest) {
        if ((log.request_endpoint?.trim() ?? '').startsWith('model_test')) return false;
        if (log.request_source === 'model_test') return false;
    }
    if (options.upstreamModelMismatch !== undefined) {
        if (log.upstream_model_mismatch !== options.upstreamModelMismatch) {
            return false;
        }
    }
    if (options.search) {
        const q = options.search.trim().toLowerCase();
        if (q) {
            const num = Number(q);
            if (Number.isFinite(num) && num > 0) {
                if (log.id === num || log.channel === num) return true;
            }
            const userName = (log.user_name ?? '').toLowerCase();
            const apiKeyName = (log.request_api_key_name ?? '').toLowerCase();
            const reqModel = (log.request_model_name ?? '').toLowerCase();
            const actModel = (log.actual_model_name ?? '').toLowerCase();
            const upstreamModel = (log.upstream_response_model ?? '').toLowerCase();
            const channelName = (log.channel_name ?? '').toLowerCase();
            const endpoint = (log.request_endpoint ?? '').toLowerCase();
            const path = (log.request_path ?? '').toLowerCase();
            const sessionKey = (log.session_key ?? '').toLowerCase();
            const error = (log.error ?? '').toLowerCase();
            const errorCode = (log.error_code ?? '').toLowerCase();
            const userAgent = (log.request_user_agent ?? '').toLowerCase();
            if (
                !userName.includes(q) &&
                !apiKeyName.includes(q) &&
                !reqModel.includes(q) &&
                !actModel.includes(q) &&
                !upstreamModel.includes(q) &&
                !channelName.includes(q) &&
                !endpoint.includes(q) &&
                !path.includes(q) &&
                !sessionKey.includes(q) &&
                !error.includes(q) &&
                !errorCode.includes(q) &&
                !userAgent.includes(q)
            ) {
                return false;
            }
        }
    }
    return true;
}

// 只按 id 倒序，与后端 ORDER BY id DESC 保持一致。id 是 snowflake 毫秒时间戳且严格
// 单调递增，比秒级的 time 精度高 1000 倍；先比 time 会让同一秒内的行退化成任意顺序，
// 表现为一批快速失败的请求整块压在耗时较长的成功请求上方。
export function compareRelayLogsDesc(a: RelayLog, b: RelayLog) {
    return b.id - a.id;
}
