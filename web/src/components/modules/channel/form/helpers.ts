import { ChannelType } from '@/api/endpoints/channel';

const CHANNEL_BASE_URL_SUFFIXES: Partial<Record<ChannelType, string[]>> = {
    [ChannelType.OpenAIChat]: ['/v1/chat/completions', '/chat/completions', '/v1/models', '/models', '/v1'],
    [ChannelType.OpenAIResponse]: ['/v1/responses', '/responses', '/v1/models', '/models', '/v1'],
    [ChannelType.OpenAIEmbedding]: ['/v1/embeddings', '/embeddings', '/v1/models', '/models', '/v1'],
    [ChannelType.Anthropic]: ['/v1/messages', '/messages', '/v1/models', '/v1'],
    [ChannelType.Gemini]: ['/v1beta/models', '/v1/models', '/models', '/v1beta', '/v1'],
};

export function isCustomOpenAIChat(type: ChannelType) {
    return type === ChannelType.CustomOpenAIChat;
}
export function isSystemOneChannel(type: ChannelType) {
    return type === ChannelType.SystemOne;
}
export function modelListSyncDisabled(type: ChannelType) {
    return isCustomOpenAIChat(type) || isSystemOneChannel(type);
}
// Custom channels allow manual refresh, but still cannot auto-sync.
export function modelRefreshDisabled(type: ChannelType) {
    return isSystemOneChannel(type);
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
