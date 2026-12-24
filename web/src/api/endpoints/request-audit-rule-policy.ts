import type { RequestAuditConfig, RequestAuditPlanChannel, RequestAuditRule } from './request-audit';

export type RequestAuditRuleTargets = { user_ids?: number[]; plan_ids?: number[]; channel_ids?: number[] };
export type RequestAuditRulePolicy = { targets?: RequestAuditRuleTargets; on_error?: 'allow' | 'block' };

const axes = ['user_ids', 'plan_ids', 'channel_ids'] as const;
const isAxis = (key: string): key is keyof RequestAuditRuleTargets => axes.some((axis) => axis === key);

/** Missing fields inherit legacy behavior. Never repair an invalid target into an unscoped rule. */
export function readRulePolicy(rule: { targets?: unknown; on_error?: unknown }, at = 'rule'): RequestAuditRulePolicy {
    const policy: RequestAuditRulePolicy = {};
    if (rule.on_error !== undefined) {
        if (rule.on_error !== 'allow' && rule.on_error !== 'block') throw new Error(`${at}.on_error: expected allow or block`);
        policy.on_error = rule.on_error;
    }
    if (rule.targets === undefined) return policy;
    const raw = rule.targets;
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) throw new Error(`${at}.targets: expected an object`);
    const targets: RequestAuditRuleTargets = {};
    for (const [key, ids] of Object.entries(raw)) {
        if (!isAxis(key)) throw new Error(`${at}.targets: unknown dimension`);
        if (!Array.isArray(ids) || ids.length === 0) throw new Error(`${at}.targets.${key}: expected nonempty ID list`);
        const values = new Set<number>();
        for (const id of ids) {
            if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) {
                throw new Error(`${at}.targets.${key}: expected positive safe integer IDs`);
            }
            values.add(id);
        }
        targets[key] = [...values].sort((a, b) => a - b);
    }
    if (Object.keys(targets).length === 0) throw new Error(`${at}.targets: expected at least one dimension`);
    policy.targets = targets;
    return policy;
}

export function rulePolicyError(rules: RequestAuditRule[]): string | null {
    try {
        rules.forEach((rule, index) => readRulePolicy(rule, `rules[${index}]`));
        return null;
    } catch (error) {
        return (error as Error).message;
    }
}

/** Old public-scope lists normalize permissively; rule targets above must instead reject malformed input. */
export function auditIds(value: unknown): number[] {
    const ids = (Array.isArray(value) ? value : []).filter((id): id is number => typeof id === 'number' && Number.isInteger(id) && id > 0);
    return [...new Set(ids)].sort((a, b) => a - b);
}

export function auditPlanChannels(value: unknown): RequestAuditPlanChannel[] {
    const seen = new Map<string, RequestAuditPlanChannel>();
    for (const raw of Array.isArray(value) ? value : []) {
        const pair = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
        const [planID] = auditIds([pair.plan_id]);
        const [channelID] = auditIds([pair.channel_id]);
        if (planID > 0 && channelID > 0) seen.set(`${planID}:${channelID}`, { plan_id: planID, channel_id: channelID });
    }
    return [...seen.values()].sort((a, b) => a.plan_id - b.plan_id || a.channel_id - b.channel_id);
}

export function publicIncludes(config: RequestAuditConfig, respectExcludes: boolean): boolean {
    const excludedPlans = new Set(respectExcludes ? auditIds(config.exclude_plan_ids) : []);
    const excludedChannels = new Set(respectExcludes ? auditIds(config.exclude_channel_ids) : []);
    const excludedPairs = new Set(respectExcludes ? auditPlanChannels(config.exclude_plan_channels).map((p) => `${p.plan_id}:${p.channel_id}`) : []);
    return auditIds(config.plan_ids).some((id) => !excludedPlans.has(id))
        || auditIds(config.channel_ids).some((id) => !excludedChannels.has(id))
        || auditPlanChannels(config.plan_channels).some((p) => !excludedPlans.has(p.plan_id)
            && !excludedChannels.has(p.channel_id) && !excludedPairs.has(`${p.plan_id}:${p.channel_id}`));
}

/** Existence, not a per-request authorization: a pair exclusion cannot cover an entire plan/channel/user. */
export function hasReachableRuleTarget(targets: RequestAuditRuleTargets, config: RequestAuditConfig): boolean {
    return Boolean(targets.user_ids?.length
        || targets.plan_ids?.some((id) => !config.exclude_plan_ids?.includes(id))
        || targets.channel_ids?.some((id) => !config.exclude_channel_ids?.includes(id)));
}
