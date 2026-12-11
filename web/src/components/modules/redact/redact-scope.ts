/** 脱敏范围页的纯函数：草稿比较与「这个渠道到底脱不脱敏」的覆盖统计。
 *  本文件被 web/tests/redact-scope.test.cjs 直接加载，只许相对路径导入；
 *  放行判定不在这里重写，一律走共享 policyScopeAllows（后端 AuditsTarget 的前端镜像）。 */
import {
    normalizePolicyScope, policyScopeAllows,
    type PlanChannelTarget, type PolicyScopeFields,
} from '../../components/common/policy-scope/scope-logic';

/** 一个渠道的覆盖：目标 = 没有方案这一次（plan 0）+ 每个在册方案各一次。 */
export type ChannelScopeCoverage = {
    /** all = 每个目标都脱敏；partial = 只有一部分；none = 一个都不脱敏。 */
    kind: 'all' | 'partial' | 'none';
    covered: number;
    total: number;
};

/**
 * 渠道覆盖统计：逐条用 policyScopeAllows 判定，并集/排除口径与后端完全一致。
 * plan 0 永远算一个目标——整渠道包含、整渠道排除都只靠它体现，不能因为「有方案」就丢掉。
 */
export function channelScopeCoverage(
    scope: PolicyScopeFields,
    channelID: number,
    planIDs: readonly number[],
): ChannelScopeCoverage {
    // 非正整数与重复项不进目标数：脏 ID 不能把分母撑大，也不能让 0 冒充方案。
    const plans = [...new Set(planIDs.filter((id) => Number.isInteger(id) && id > 0))];
    const targets = [0, ...plans];
    const covered = Number.isInteger(channelID) && channelID > 0
        ? targets.filter((planID) => policyScopeAllows(scope, planID, channelID)).length
        : 0;
    const kind = covered === 0 ? 'none' : covered === targets.length ? 'all' : 'partial';
    return { kind, covered, total: targets.length };
}

/**
 * 草稿与保存态的比较口径：先归一（未知模式 off、去重、升序、丢脏值），再按固定键序出串。
 * 同样内容、只是顺序不同的两份 scope 必须给出同一个 key，否则动作行会误报。
 */
export function redactScopeKey(value: PolicyScopeFields): string {
    const normalized = normalizePolicyScope(value);
    const pairs = (targets: PlanChannelTarget[]) => targets.map((pair) => `${pair.plan_id}:${pair.channel_id}`);
    return JSON.stringify([
        normalized.scope,
        normalized.plan_ids,
        normalized.channel_ids,
        pairs(normalized.plan_channels),
        normalized.exclude_plan_ids,
        normalized.exclude_channel_ids,
        pairs(normalized.exclude_plan_channels),
    ]);
}

/** 两份范围是否同一份（顺序与重复项不影响结论）。 */
export function sameRedactScope(left: PolicyScopeFields, right: PolicyScopeFields): boolean {
    return redactScopeKey(left) === redactScopeKey(right);
}
