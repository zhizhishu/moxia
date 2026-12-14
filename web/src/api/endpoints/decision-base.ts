/**
 * 全站共享的决策模型公共底座配置（settings 键 decision_base）。
 * 思路改编自 gpt-load (MIT) internal/jev/config.go + JevSettingsEditor.vue。
 */

export const DECISION_BASE_KEY = 'decision_base' as const;
export const DECISION_BASE_DEFAULT_TIMEOUT = 2;
export const DECISION_BASE_MIN_TIMEOUT = 1;
export const DECISION_BASE_MAX_TIMEOUT = 60;

export interface DecisionBaseConfig {
    channel_id: number;
    model: string;
    timeout_seconds: number;
}

export function defaultDecisionBase(): DecisionBaseConfig {
    return {
        channel_id: 0,
        model: '',
        timeout_seconds: DECISION_BASE_DEFAULT_TIMEOUT,
    };
}

export function parseDecisionBase(raw: string | undefined | null): DecisionBaseConfig {
    const trimmed = typeof raw === 'string' ? raw.trim() : '';
    if (!trimmed) return defaultDecisionBase();
    try {
        const parsed = JSON.parse(trimmed) as Partial<DecisionBaseConfig>;
        const channelId = typeof parsed.channel_id === 'number' && Number.isFinite(parsed.channel_id) && parsed.channel_id > 0
            ? Math.trunc(parsed.channel_id)
            : 0;
        const model = typeof parsed.model === 'string' ? parsed.model.trim() : '';
        const rawTimeout = typeof parsed.timeout_seconds === 'number' && Number.isFinite(parsed.timeout_seconds)
            ? Math.trunc(parsed.timeout_seconds)
            : 0;
        const timeoutSeconds = rawTimeout >= DECISION_BASE_MIN_TIMEOUT && rawTimeout <= DECISION_BASE_MAX_TIMEOUT
            ? rawTimeout
            : DECISION_BASE_DEFAULT_TIMEOUT;
        return {
            channel_id: channelId,
            model,
            timeout_seconds: timeoutSeconds,
        };
    } catch {
        return defaultDecisionBase();
    }
}

export function buildDecisionBaseSetting(config: DecisionBaseConfig): string {
    const channelId = Number.isFinite(config.channel_id) && config.channel_id > 0 ? Math.trunc(config.channel_id) : 0;
    const model = (config.model ?? '').trim();
    const rawTimeout = Number.isFinite(config.timeout_seconds) ? Math.trunc(config.timeout_seconds) : 0;
    const timeoutSeconds = rawTimeout >= DECISION_BASE_MIN_TIMEOUT && rawTimeout <= DECISION_BASE_MAX_TIMEOUT
        ? rawTimeout
        : DECISION_BASE_DEFAULT_TIMEOUT;
    if (channelId === 0 && model === '') {
        return '';
    }
    return JSON.stringify({
        channel_id: channelId,
        model,
        timeout_seconds: timeoutSeconds,
    });
}
