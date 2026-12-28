/**
 * 决策与审查扩展契约类型（与后端 Lane 2 DTO 对齐，避免撑破 494/500 行的 request-audit.ts）。
 */

export type AuditStageMode = 'off' | 'observe' | 'block';
export type DecisionTriggerMode = 'always' | 'escalate';

export interface OpenAIGrayZone {
    low: number;
    high: number;
}

export interface AuditStageConfig {
    mode?: AuditStageMode;
}

export interface DecisionStageConfig {
    mode?: AuditStageMode;
    trigger?: DecisionTriggerMode;
}

export interface AuditBlocksByStage {
    local: number;
    openai: number;
    decisions: number;
    reply: number;
    policy: number;
}

export interface AuditRuleHitStat {
    rule_id: string;
    hits: number;
    blocks: number;
    last_at?: string;
}

export type AuditCloudUsage = {
    date: string;
    method: 'openai' | 'decisions';
    model: string;
    rounds: number;
    dispatches: number;
    legacy_rounds: number;
    cache_hits: number;
    input_tokens: number;
    output_tokens: number;
    missing_usage_calls: number;
    estimated_rounds: number;
    unpriced_rounds: number;
    unknown_rounds: number;
    blocked: number;
    cost: number;
    estimated_cost: number;
};

export interface PurgeDecisionCacheResponse {
    cleared: number;
}
