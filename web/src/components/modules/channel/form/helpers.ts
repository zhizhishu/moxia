import { ChannelType } from '@/api/endpoints/channel';
import type { ChannelCloak } from '@/api/endpoints/channel/hooks/types';

export function normalizeCloakFastMode(raw?: string | null): '' | 'on' | 'off' {
    const value = raw?.trim().toLowerCase();
    return value === 'on' || value === 'off' ? value : '';
}

export function buildChannelCloakPayload(src: {
    cloak_mode?: string;
    cloak_profile_id?: number;
    cloak_shape?: string;
    cloak_fast_mode?: string | null;
}): ChannelCloak {
    const fastMode = normalizeCloakFastMode(src.cloak_fast_mode);
    return {
        mode: src.cloak_mode || 'auto',
        profile_id: src.cloak_profile_id ?? 0,
        shape: src.cloak_shape || '',
        ...(fastMode ? { fast_mode: fastMode } : {}),
    };
}

const CHANNEL_BASE_URL_SUFFIXES: Partial<Record<ChannelType, string[]>> = {
    [ChannelType.OpenAIChat]: ['/v1/chat/completions', '/chat/completions', '/v1/models', '/models', '/v1'],
    [ChannelType.OpenAIResponse]: ['/v1/responses', '/responses', '/v1/models', '/models', '/v1'],
    [ChannelType.OpenAIEmbedding]: ['/v1/embeddings', '/embeddings', '/v1/models', '/models', '/v1'],
    [ChannelType.Anthropic]: ['/v1/messages', '/messages', '/v1/models', '/v1'],
    [ChannelType.Gemini]: ['/v1beta/models', '/v1/models', '/models', '/v1beta', '/v1'],
    [ChannelType.OpenAIDecisions]: ['/v1/decisions', '/decisions', '/v1/models', '/models', '/v1'],
    [ChannelType.OpenAIModeration]: ['/v1/moderations', '/moderations', '/v1/models', '/models', '/v1'],
};

export function isCustomOpenAIChat(type: ChannelType) {
    return type === ChannelType.CustomOpenAIChat;
}
export function isSystemOneChannel(type: ChannelType) {
    return type === ChannelType.SystemOne;
}
export function isOpenAIDecisionsChannel(type: ChannelType) {
    return type === ChannelType.OpenAIDecisions;
}
export function isOpenAIModerationChannel(type: ChannelType) {
    return type === ChannelType.OpenAIModeration;
}
/** 专用审计渠道：SystemOne(7) / OpenAI Decisions(8) / OpenAI Moderation(9)——各自只服务一条非聊天端点。 */
export function isDedicatedAuditChannel(type: ChannelType) {
    return isSystemOneChannel(type) || isOpenAIDecisionsChannel(type) || isOpenAIModerationChannel(type);
}
/**
 * 自动同步模型列表一直关着的渠道：自定义(6) 和三类专用审计渠道(7/8/9)。
 *
 * 自动同步是后台定期拉模型列表，而这些类型都没有「稳定的 model 列表地址」这层语义：
 * SystemOne 只对 /v1/systemone 负责，Decisions/Moderation 只对 /v1/decisions、/v1/moderations
 * 负责（都不是 OpenAI 的聊天 /v1/models），自定义渠道的地址是用户自己写的一条完整请求网址。
 * 所以自动同步是有意不做的，不是漏了。
 */
export function modelListSyncDisabled(type: ChannelType) {
    return isCustomOpenAIChat(type) || isDedicatedAuditChannel(type);
}

/**
 * 手动刷新**没有任何类型需要禁用**（含 SystemOne / type 7）：手动刷新是管理员的一次
 * 显式动作，后端只用它拉「候选模型」——候选不是网关授权，也不代表这些模型在代理路径
 * 上能用；上游没有 models 接口时照样可以手填模型名。
 *
 * 保留函数形态（而不是写成常量）让调用方继续按渠道类型询问；将来真有类型连候选都
 * 拉不了，只需在这里把它加回集合。
 */
const MANUAL_MODEL_REFRESH_BLOCKED_TYPES = new Set<ChannelType>();
export function modelRefreshDisabled(type: ChannelType) {
    return MANUAL_MODEL_REFRESH_BLOCKED_TYPES.has(type);
}

// 推荐只是候选，不代表网关授权；模型名出处：jev-* 见 reference/repos/gpt-load-learning/internal/catalog/official.json，
// gpt-6-luna 见 web/src/lib/channel-test.ts 与 web/src/api/endpoints/request-audit.ts（仓内唯一已知 Decisions 模型名，不得编造）。
const RECOMMENDED_MODELS: Partial<Record<ChannelType, readonly string[]>> = {
    [ChannelType.SystemOne]: ['jev-latest', 'jev-1.13.0', 'jev-preview'],
    [ChannelType.OpenAIDecisions]: ['gpt-6-luna'],
    [ChannelType.OpenAIModeration]: ['omni-moderation-latest', 'omni-moderation-2024-09-26', 'text-moderation-latest'],
};
export function recommendedModelsForChannelType(type: ChannelType): readonly string[] {
    return RECOMMENDED_MODELS[type] ?? [];
}
// 正则不带 g 标志（避免 lastIndex 状态）
const RELEVANT_MODEL_PATTERNS: Partial<Record<ChannelType, RegExp>> = {
    [ChannelType.SystemOne]: /jev|systemone|decision|typesafe/i,
    [ChannelType.OpenAIDecisions]: /decision|luna|jev|audit|guard|shield/i,
    [ChannelType.OpenAIModeration]: /moderation/i,
};
export function partitionFetchedModelsForChannelType(type: ChannelType, models: readonly string[]): { relevant: string[]; other: string[]; smartFiltered: boolean } {
    const pattern = RELEVANT_MODEL_PATTERNS[type];
    if (!pattern) return { relevant: [...models], other: [], smartFiltered: false };
    const relevant: string[] = [];
    const other: string[] = [];
    for (const model of models) {
        (pattern.test(model) ? relevant : other).push(model);
    }
    // 有关键词但 0 命中或全命中都没有可筛的余地：全部 relevant，绝不把列表藏空。
    if (relevant.length === 0 || other.length === 0) {
        return { relevant: [...models], other: [], smartFiltered: false };
    }
    return { relevant, other, smartFiltered: true };
}
export function isChatShapeChannel(type: ChannelType) {
    return type === ChannelType.OpenAIChat || type === ChannelType.CustomOpenAIChat;
}

function stripKnownEndpointSuffix(type: ChannelType, pathname: string) {
    let path = pathname.replace(/\/+$/, '');
    if (!path || path === '/') return '';
    if (type === ChannelType.Gemini) {
        const lowerPath = path.toLowerCase();
        if (lowerPath.includes(':generatecontent') || lowerPath.includes(':streamgeneratecontent')) {
            for (const marker of ['/v1beta/models/', '/v1/models/', '/models/']) {
                const idx = lowerPath.lastIndexOf(marker);
                if (idx >= 0) {
                    path = path.slice(0, idx).replace(/\/+$/, '');
                    break;
                }
            }
        }
    }
    const lowerPath = path.toLowerCase();
    for (const suffix of CHANNEL_BASE_URL_SUFFIXES[type] ?? []) {
        if (lowerPath === suffix || lowerPath.endsWith(suffix)) {
            path = path.slice(0, path.length - suffix.length).replace(/\/+$/, '');
            break;
        }
    }
    return path;
}

export function normalizeBaseUrlForChannelType(type: ChannelType, value: string) {
    const trimmed = value.trim();
    if (!trimmed || !(type in CHANNEL_BASE_URL_SUFFIXES)) return trimmed;
    try {
        const parsed = new URL(trimmed);
        parsed.pathname = stripKnownEndpointSuffix(type, parsed.pathname);
        return parsed.toString().replace(/\/$/, '');
    } catch {
        if (type === ChannelType.Gemini) {
            return trimmed
                .replace(/\/(?:v1beta\/models|v1\/models|models)\/[^?#]+:(?:streamGenerateContent|generateContent)\/?$/i, '')
                .replace(/\/(?:v1beta\/models|v1\/models|models|v1beta|v1)\/?$/i, '');
        }
        return trimmed.replace(/\/(?:v1\/chat\/completions|chat\/completions|v1\/responses|responses|v1\/embeddings|embeddings|v1\/messages|messages|v1\/models|models|v1)\/?$/i, '');
    }
}

export type ParamOverrideState =
    | { kind: 'empty' }
    | { kind: 'valid'; count: number; keys: string }
    | { kind: 'notObject' }
    | { kind: 'invalid'; reason: string };

export function inspectParamOverride(raw: string): ParamOverrideState {
    const s = raw.trim();
    if (!s) return { kind: 'empty' };
    let parsed: unknown;
    try {
        parsed = JSON.parse(s);
    } catch (e) {
        return { kind: 'invalid', reason: e instanceof Error ? e.message : String(e) };
    }
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
        return { kind: 'notObject' };
    }
    const keys = Object.keys(parsed as Record<string, unknown>);
    return { kind: 'valid', count: keys.length, keys: keys.join(', ') };
}

export function tidyParamOverride(raw: string): string | null {
    let s = raw.trim();
    if (!s) return '';
    if (s[0] !== '{' && s[0] !== '[') {
        const marks = [s.indexOf('{'), s.indexOf('[')].filter((i) => i >= 0);
        if (marks.length) s = s.slice(Math.min(...marks));
    }
    try {
        return JSON.stringify(JSON.parse(s), null, 2);
    } catch {
        return null;
    }
}
