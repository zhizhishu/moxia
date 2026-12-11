// 策略范围（PolicyScope）的唯一数据形状与状态机：三档模式 + 三组包含 + 三组排除。
// 纯函数、零 React / next-intl / next 依赖；只 import 同目录的纯标签模块（相对路径），
// 因此 npm test 与 Go SSR 夹具都能直接加载，也不会有别名解析问题。
//
// 后端口径（internal/relay/requestaudit/scope.go 的 AuditsTarget，逐条照抄）：
//   1. off → 不审；
//   2. 排除先扣：整方案（exclude_plan_ids）、整渠道（exclude_channel_ids）、方案内的这个渠道
//      （exclude_plan_channels，双正才比）任一命中 → 不审，global 也不例外；
//   3. global → 审；
//   4. channels → 整渠道 ∪ 整方案 ∪ 方案内渠道 命中才审；
//   5. 其余/脏值一律不审。plan 0 = 这次请求没有方案：plan 维不参与（永远不命中方案列表）。
//
// 改动只走「一组一键」：每个 toggle 只碰自己那一组，绝不清另一组（排除永远优先是读口径，
// 不是写口径）。列表一律归一成「去重、正整数、升序」，和 parseRequestAuditConfig 同口径。

import {
    positiveIDs, positivePairs, scopePreviewText, toggleScopeID, toggleScopePair,
    type PlanChannelTarget, type ScopeLookups, type ScopePlan, type ScopeTranslate,
} from './scope-labels';

export type {
    PlanChannelTarget, ScopeCarrier, ScopeChannel, ScopeExcludeFields, ScopeLookups, ScopePlan, ScopeRef, ScopeRefKind,
    ScopeRefPart, ScopeTargets, ScopeTranslate,
} from './scope-labels';
export {
    addScopeTarget, channelLabel, channelRef, comboOf, comboRef, orderedComboChannels, parseScopeIDs, planLabel, planRef,
    refExcluded, refLabel, refParts, refsLabel, sameScopeRef, scopeExcludeTargets, scopeFullyExcluded, scopeHasTarget,
    scopePreviewText, scopeRefs, scopeTargets, showsExcludePriority, toggleScopeTarget, withScopeExcludeTargets,
    withScopeTargets,
} from './scope-labels';

/** 三档范围：off 关闭 / global 全站 / channels 指定目标（与后端 Config.Scope 的规范值一致）。 */
export type PolicyScopeMode = 'off' | 'global' | 'channels';

/** 范围的全部字段（Redact / Prompt / 审查三类配置都带这七个键，可直接互相传）。 */
export type PolicyScopeFields = {
    scope: PolicyScopeMode;
    plan_ids: number[];
    channel_ids: number[];
    plan_channels: PlanChannelTarget[];
    exclude_plan_ids: number[];
    exclude_channel_ids: number[];
    exclude_plan_channels: PlanChannelTarget[];
};

/** 规范化的策略范围（组件与接口共用这一个形状）。 */
export type PolicyScope = PolicyScopeFields;

/** 「要不要放行」判定器：默认 policyScopeAllows（后端口径），提示词规则等可换自己的包含语义。 */
export type PolicyScopeAllows = (value: PolicyScopeFields, planID: number, channelID: number) => boolean;

export function emptyPolicyScope(mode: PolicyScopeMode = 'off'): PolicyScope {
    return {
        scope: mode,
        plan_ids: [],
        channel_ids: [],
        plan_channels: [],
        exclude_plan_ids: [],
        exclude_channel_ids: [],
        exclude_plan_channels: [],
    };
}

/** 模式归一：大小写/空白容错，历史值 custom 等同 channels，其余（含空）一律 off（脏数据只可能少放行）。 */
export function normalizePolicyScopeMode(raw: unknown): PolicyScopeMode {
    const mode = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
    if (mode === 'global' || mode === 'channels') return mode;
    return mode === 'custom' ? 'channels' : 'off';
}

/** 任意来源（设置 JSON / 接口返回 / 草稿）→ 规范 PolicyScope：未知模式按 off，非法 ID / pair 直接丢掉。 */
export function normalizePolicyScope(raw: unknown): PolicyScope {
    const record = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
    return {
        scope: normalizePolicyScopeMode(record.scope),
        plan_ids: positiveIDs(record.plan_ids),
        channel_ids: positiveIDs(record.channel_ids),
        plan_channels: positivePairs(record.plan_channels),
        exclude_plan_ids: positiveIDs(record.exclude_plan_ids),
        exclude_channel_ids: positiveIDs(record.exclude_channel_ids),
        exclude_plan_channels: positivePairs(record.exclude_plan_channels),
    };
}

function hasID(ids: number[] | undefined, id: number): boolean {
    return id > 0 && (ids ?? []).includes(id);
}

function hasPair(pairs: PlanChannelTarget[] | undefined, planID: number, channelID: number): boolean {
    return planID > 0 && channelID > 0
        && (pairs ?? []).some((pair) => pair.plan_id === planID && pair.channel_id === channelID);
}

/**
 * 「这次请求（方案 planID + 渠道 channelID）要不要处理」——后端 AuditsTarget 的前端镜像。
 * 只管范围：总开关（enabled）由调用方自己先判。planID = 0 表示这次请求没有方案。
 */
export function policyScopeAllows(value: PolicyScopeFields, planID: number, channelID: number): boolean {
    const mode = normalizePolicyScopeMode(value.scope);
    if (mode === 'off') return false;
    if (hasID(value.exclude_plan_ids, planID)) return false;
    if (hasID(value.exclude_channel_ids, channelID)) return false;
    if (hasPair(value.exclude_plan_channels, planID, channelID)) return false;
    if (mode === 'global') return true;
    if (hasID(value.channel_ids, channelID)) return true;
    if (hasID(value.plan_ids, planID)) return true;
    return hasPair(value.plan_channels, planID, channelID);
}

/** 非正整数 ID 一律视为「没有这一项」：原样返回，不动任何组（不写脏值进草稿）。 */
function validID(id: number): boolean {
    return Number.isInteger(id) && id > 0;
}

export function togglePlanInclude(value: PolicyScope, planID: number): PolicyScope {
    return validID(planID) ? { ...value, plan_ids: toggleScopeID(value.plan_ids, planID) } : value;
}

export function togglePlanExclude(value: PolicyScope, planID: number): PolicyScope {
    return validID(planID) ? { ...value, exclude_plan_ids: toggleScopeID(value.exclude_plan_ids, planID) } : value;
}

export function toggleChannelInclude(value: PolicyScope, channelID: number): PolicyScope {
    return validID(channelID) ? { ...value, channel_ids: toggleScopeID(value.channel_ids, channelID) } : value;
}

export function toggleChannelExclude(value: PolicyScope, channelID: number): PolicyScope {
    return validID(channelID) ? { ...value, exclude_channel_ids: toggleScopeID(value.exclude_channel_ids, channelID) } : value;
}

export function togglePlanChannelInclude(value: PolicyScope, planID: number, channelID: number): PolicyScope {
    if (!validID(planID) || !validID(channelID)) return value;
    return { ...value, plan_channels: toggleScopePair(value.plan_channels, { plan_id: planID, channel_id: channelID }) };
}

export function togglePlanChannelExclude(value: PolicyScope, planID: number, channelID: number): PolicyScope {
    if (!validID(planID) || !validID(channelID)) return value;
    return {
        ...value,
        exclude_plan_channels: toggleScopePair(value.exclude_plan_channels, { plan_id: planID, channel_id: channelID }),
    };
}

/** 写回调用方自己的配置：只换范围这七个键（enabled、规则、模型等原样带回）。 */
export function withPolicyScope<T extends PolicyScopeFields>(config: T, next: PolicyScopeFields): T {
    return {
        ...config,
        scope: next.scope,
        plan_ids: next.plan_ids,
        channel_ids: next.channel_ids,
        plan_channels: next.plan_channels,
        exclude_plan_ids: next.exclude_plan_ids,
        exclude_channel_ids: next.exclude_channel_ids,
        exclude_plan_channels: next.exclude_plan_channels,
    };
}

/**
 * 矩阵上的「整块」点击：global 模式只切整方案排除（全站立刻跟随），channels 模式只切整方案包含。
 * off 下矩阵不渲染，按包含处理（不猜、不静默改模式）。
 */
export function toggleMatrixPlan(value: PolicyScope, planID: number): PolicyScope {
    return normalizePolicyScopeMode(value.scope) === 'global' ? togglePlanExclude(value, planID) : togglePlanInclude(value, planID);
}

/**
 * 矩阵里的渠道芯片点击：全站模式或整方案已包含 → 只切「方案内渠道排除」（−）；
 * 否则只切「方案内渠道包含」（+）。不动整方案与整渠道，排除优先照旧。
 */
export function toggleMatrixChannel(value: PolicyScope, planID: number, channelID: number): PolicyScope {
    if (!validID(planID)) return value;
    const wholePlan = normalizePolicyScopeMode(value.scope) === 'global' || hasID(value.plan_ids, planID);
    return wholePlan ? togglePlanChannelExclude(value, planID, channelID) : togglePlanChannelInclude(value, planID, channelID);
}

/** 矩阵整块上的状态（文案在组件里查，这里只给结构化的真值）。 */
export type PlanTileStatus = 'globalOn' | 'planExcluded' | 'wholePlanOn' | 'notSelected';

export type PlanTileState = {
    status: PlanTileStatus;
    /** 全站模式。 */
    global: boolean;
    /** 整方案被 exclude_plan_ids 排除（琥珀：排除优先）。 */
    excluded: boolean;
    /** 整方案在 plan_ids 里（channels 模式）。 */
    wholePlan: boolean;
    /** 参与统计的候选渠道数：成员渠道 ∪ 显式方案内渠道 ∪ 整渠道（去重）。 */
    candidates: number;
    /** 按 allows 真会处理的候选渠道数；整方案被排除时恒为 0。只有 notSelected 会显示它。 */
    effectiveChannels: number;
};

/** 一块方案卡的真值：状态优先级 = 排除 → 全站 → 整方案 → 未选。 */
export function planTileState(value: PolicyScopeFields, plan: ScopePlan, allows: PolicyScopeAllows = policyScopeAllows): PlanTileState {
    const mode = normalizePolicyScopeMode(value.scope);
    const global = mode === 'global';
    const excluded = hasID(value.exclude_plan_ids, plan.id);
    const wholePlan = hasID(value.plan_ids, plan.id);
    const candidates = [...new Set([
        ...(plan.member_channel_ids ?? []),
        ...(value.plan_channels ?? []).filter((pair) => pair.plan_id === plan.id).map((pair) => pair.channel_id),
        ...(value.channel_ids ?? []),
    ].filter(validID))];
    const effectiveChannels = excluded ? 0 : candidates.filter((channelID) => allows(value, plan.id, channelID)).length;
    const status: PlanTileStatus = excluded
        ? 'planExcluded'
        : global ? 'globalOn' : wholePlan ? 'wholePlanOn' : 'notSelected';
    return { status, global, excluded, wholePlan, candidates: candidates.length, effectiveChannels };
}

/** 矩阵芯片的标签：跟随 / 整渠道 / 方案内 / 未包含 / 整方案排除 / 整渠道排除 / 方案内排除。 */
export type ChannelChipTag =
    | 'follow' | 'wholeChannel' | 'perPlan' | 'notIncluded'
    | 'planExcluded' | 'channelExcluded' | 'perPlanExcluded';

export type ChannelChipState = {
    tag: ChannelChipTag;
    /** 任一排除命中（琥珀，chip 上是 −）。 */
    blocked: boolean;
    /** 按 allows 真会处理这个渠道（绿色）。 */
    effective: boolean;
    /** aria-pressed：全站/整方案包含时压在这颗芯片自己的 pair 排除上，否则压在 pair 包含上。 */
    pressed: boolean;
};

/** 一颗渠道芯片的真值：排除（整方案 → 整渠道 → 方案内）永远盖过包含。 */
export function channelChipState(
    value: PolicyScopeFields, planID: number, channelID: number, allows: PolicyScopeAllows = policyScopeAllows,
): ChannelChipState {
    const inherited = normalizePolicyScopeMode(value.scope) === 'global' || hasID(value.plan_ids, planID);
    const planOut = hasID(value.exclude_plan_ids, planID);
    const wholeOut = hasID(value.exclude_channel_ids, channelID);
    const pairOut = hasPair(value.exclude_plan_channels, planID, channelID);
    const wholeIn = hasID(value.channel_ids, channelID);
    const pairIn = hasPair(value.plan_channels, planID, channelID);
    const tag: ChannelChipTag = planOut ? 'planExcluded' : wholeOut ? 'channelExcluded' : pairOut ? 'perPlanExcluded'
        : inherited ? 'follow' : wholeIn ? 'wholeChannel' : pairIn ? 'perPlan' : 'notIncluded';
    return { tag, blocked: planOut || wholeOut || pairOut, effective: allows(value, planID, channelID), pressed: inherited ? pairOut : pairIn };
}

/**
 * 一句话范围摘要（与 risk-audit 的 scopePreviewText 同一套 key、逐字一致）；
 * 与 scopePreviewText 的差别只有一处：这里先把脏值/重复项归一，再生成人话。
 * 实时行用 translate，最终展示给人看时传本地化 t 就行。
 */
export function policyScopeSummaryText(t: ScopeTranslate, value: PolicyScopeFields, lookups: ScopeLookups = {}): string {
    return scopePreviewText(t, normalizePolicyScope(value), lookups);
}

/** 查表里已经不存在的残留引用（包含与排除两侧合并）：调用方必须在两套查表都加载完之后再用。 */
export type PolicyScopeOrphans = {
    plan_ids: number[];
    channel_ids: number[];
    plan_channels: PlanChannelTarget[];
    /** 需要清掉的残留条目数；0 = 没有残留。 */
    count: number;
};

/**
 * 找出「方案/渠道已被删掉」的残留引用（包含与排除两侧一起算）。
 * 两套查表任一缺失时不做判断（返回空）——空表不等于「全都删了」，宁可少标不可整片清空。
 */
export function findPolicyScopeOrphans(value: PolicyScopeFields, lookups: ScopeLookups): PolicyScopeOrphans {
    const plans = lookups.plans;
    const channels = lookups.channels;
    if (!plans || !channels) return { plan_ids: [], channel_ids: [], plan_channels: [], count: 0 };
    const planIDs = new Set(plans.map((plan) => plan.id));
    const channelIDs = new Set(channels.map((channel) => channel.id));
    const stalePlan = (id: number) => !planIDs.has(id);
    const staleChannel = (id: number) => !channelIDs.has(id);
    const plan_ids = [...new Set([...value.plan_ids, ...value.exclude_plan_ids].filter(stalePlan))].sort((a, b) => a - b);
    const channel_ids = [...new Set([...value.channel_ids, ...value.exclude_channel_ids].filter(staleChannel))].sort((a, b) => a - b);
    const pairs = new Map<string, PlanChannelTarget>();
    for (const pair of [...value.plan_channels, ...value.exclude_plan_channels]) {
        if (stalePlan(pair.plan_id) || staleChannel(pair.channel_id)) pairs.set(`${pair.plan_id}:${pair.channel_id}`, pair);
    }
    const plan_channels = [...pairs.values()].sort((a, b) => a.plan_id - b.plan_id || a.channel_id - b.channel_id);
    return { plan_ids, channel_ids, plan_channels, count: plan_ids.length + channel_ids.length + plan_channels.length };
}

/** 清掉残留引用（模式与其余各项不动）；没有残留学原样返回。 */
export function clearPolicyScopeOrphans(value: PolicyScope, lookups: ScopeLookups): PolicyScope {
    const orphans = findPolicyScopeOrphans(value, lookups);
    if (orphans.count === 0) return value;
    const stalePlans = new Set(orphans.plan_ids);
    const staleChannels = new Set(orphans.channel_ids);
    const stalePairs = new Set(orphans.plan_channels.map((pair) => `${pair.plan_id}:${pair.channel_id}`));
    const keepPair = (pair: PlanChannelTarget) => !stalePairs.has(`${pair.plan_id}:${pair.channel_id}`);
    return {
        ...value,
        plan_ids: value.plan_ids.filter((id) => !stalePlans.has(id)),
        channel_ids: value.channel_ids.filter((id) => !staleChannels.has(id)),
        plan_channels: value.plan_channels.filter(keepPair),
        exclude_plan_ids: value.exclude_plan_ids.filter((id) => !stalePlans.has(id)),
        exclude_channel_ids: value.exclude_channel_ids.filter((id) => !staleChannels.has(id)),
        exclude_plan_channels: value.exclude_plan_channels.filter(keepPair),
    };
}
