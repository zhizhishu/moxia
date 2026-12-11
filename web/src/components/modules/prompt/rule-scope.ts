// 提示词规则的作用范围（方案 × 渠道）：放行判定、与共享策略范围选择器的互相映射、
// 以及列表/编辑区用的人话标签与一句话总结。
//
// 判定口径（语义 A，后端 lane 按同一顺序实现）：
//   1. 排除优先：整方案 / 整渠道 / 方案内渠道任一命中 → 不命中；
//   2. 方案内渠道命中 → 命中（不再要求整方案、整渠道也命中）；
//   3. 其余照旧：rulePlanAllows && ruleChannelAllows（方案与渠道取并集；两边都点名时是交集）。
//
// 纯函数、零 React / next-intl；值只 import 相对路径（同层与 ../common/policy-scope），
// 所以 web/tests 的 TS 加载器能直接跑，也不受 @ 别名影响。类型 import 走 @ 别名（编译期擦除）。

import type { PromptRuleChannelMode, PromptRulePlanMode } from '@/api/endpoints/prompt-rule';
import { normalizePolicyScope, type PolicyScope } from '../../common/policy-scope/scope-logic';
import { positiveIDs, positivePairs, type PlanChannelTarget } from '../../common/policy-scope/scope-labels';

/** 具体度层级，与后端 model.PromptRule.Tier 逐条对应：数字越大越具体，注入时排在越外侧。 */
export const PROMPT_RULE_TIER = { global: 0, plan: 1, model: 2, channel: 3 } as const;

/**
 * 判定 / 标签 / 总结只读这些字段：已归一的规则、接口行（null 列）与草稿都能直接传。
 * 方案内渠道与三组排除是新增列，老行/老夹具没有就当空，绝不因此炸掉。
 */
export type PromptRuleScopeView = {
    plan_mode?: string | null;
    plan_ids?: number[] | null;
    include_no_plan?: boolean | null;
    channel_mode?: string | null;
    channel_ids?: number[] | null;
    plan_channels?: PlanChannelTarget[] | null;
    exclude_plan_ids?: number[] | null;
    exclude_channel_ids?: number[] | null;
    exclude_plan_channels?: PlanChannelTarget[] | null;
    model_mode?: string | null;
    models?: string[] | null;
    audience?: string | null;
    position?: string | null;
};

/** 归一后的九个范围字段：选择器映射、payload 与草稿共用同一个形状。 */
export type PromptRuleScopeFields = {
    plan_mode: PromptRulePlanMode;
    plan_ids: number[];
    include_no_plan: boolean;
    channel_mode: PromptRuleChannelMode;
    channel_ids: number[];
    plan_channels: PlanChannelTarget[];
    exclude_plan_ids: number[];
    exclude_channel_ids: number[];
    exclude_plan_channels: PlanChannelTarget[];
};

/** 规则里“追加范围”的一行：某个方案里的某个渠道。 */
function pairKey(pair: PlanChannelTarget): string {
    return `${pair.plan_id}:${pair.channel_id}`;
}

function hasID(ids: number[], id: number): boolean {
    return id > 0 && ids.includes(id);
}

function hasPair(pairs: PlanChannelTarget[], planId: number, channelId: number): boolean {
    return planId > 0 && channelId > 0
        && pairs.some((pair) => pair.plan_id === planId && pair.channel_id === channelId);
}

function sameIDs(a: number[], b: number[]): boolean {
    return a.length === b.length && a.every((id, index) => id === b[index]);
}

function planModeOf(rule: PromptRuleScopeView): PromptRulePlanMode {
    return rule.plan_mode === 'selected' ? 'selected' : 'all';
}

function channelModeOf(rule: PromptRuleScopeView): PromptRuleChannelMode {
    if (rule.channel_mode === 'include') return 'include';
    return rule.channel_mode === 'exclude' ? 'exclude' : 'all';
}

/** 三组排除归一（正整数、去重、升序；缺省当空）。 */
export function promptRuleExcludes(rule: PromptRuleScopeView): Pick<
    PromptRuleScopeFields, 'exclude_plan_ids' | 'exclude_channel_ids' | 'exclude_plan_channels'
> {
    return {
        exclude_plan_ids: positiveIDs(rule.exclude_plan_ids),
        exclude_channel_ids: positiveIDs(rule.exclude_channel_ids),
        exclude_plan_channels: positivePairs(rule.exclude_plan_channels),
    };
}

/** 任何来源（已保存行 / 接口 body / 草稿）→ 规范化的九个范围字段。
 * 老的 plan_ids / channel_ids 原样浅拷（老 payload 一个字节不变），新字段归一成空列表 / 正整数。 */
export function promptRuleScopeFields(rule: PromptRuleScopeView): PromptRuleScopeFields {
    return {
        plan_mode: planModeOf(rule),
        plan_ids: [...(rule.plan_ids ?? [])],
        include_no_plan: Boolean(rule.include_no_plan),
        channel_mode: channelModeOf(rule),
        channel_ids: [...(rule.channel_ids ?? [])],
        plan_channels: positivePairs(rule.plan_channels),
        ...promptRuleExcludes(rule),
    };
}

/** 两组方案内渠道是否同一套（不看顺序与重复；缺省当空）。 */
export function samePromptRulePairs(a?: PlanChannelTarget[] | null, b?: PlanChannelTarget[] | null): boolean {
    const left = positivePairs(a).map(pairKey);
    const right = positivePairs(b).map(pairKey);
    return left.length === right.length && left.every((key, index) => key === right[index]);
}

/** 方案作用域：all 全中；selected 只看 plan_ids，没选方案的 key（plan_id=0）由 include_no_plan 兜底。 */
export function promptRulePlanAllows(rule: PromptRuleScopeView, planId: number): boolean {
    if (rule.plan_mode === 'all') return true;
    if (rule.plan_mode !== 'selected') return false;
    if (planId === 0) return Boolean(rule.include_no_plan);
    return (rule.plan_ids ?? []).includes(planId);
}

/** 渠道作用域：all / include(只在这些) / exclude(除了这些)。 */
export function promptRuleChannelAllows(rule: PromptRuleScopeView, channelId: number): boolean {
    const ids = rule.channel_ids ?? [];
    if (rule.channel_mode === 'all') return true;
    if (rule.channel_mode === 'include') return ids.includes(channelId);
    if (rule.channel_mode === 'exclude') return !ids.includes(channelId);
    return false;
}

/**
 * 「这次请求（方案 planId + 渠道 channelId）会不会加上这段」——语义 A。
 * planId = 0 表示这次请求没有方案：排除列表里的方案项与方案内渠道都不参与（双正才比）。
 */
export function promptRuleScopeAllows(rule: PromptRuleScopeView, planId: number, channelId: number): boolean {
    const excludes = promptRuleExcludes(rule);
    if (hasID(excludes.exclude_plan_ids, planId)) return false;
    if (hasID(excludes.exclude_channel_ids, channelId)) return false;
    if (hasPair(excludes.exclude_plan_channels, planId, channelId)) return false;
    if (hasPair(rule.plan_channels ?? [], planId, channelId)) return true;
    return promptRulePlanAllows(rule, planId) && promptRuleChannelAllows(rule, channelId);
}

/**
 * 规则 → 共享选择器的三档范围。规则模式只有 global（全部）与 channels（自定义），永远没有 off：
 *   - plan_mode=all 且渠道不是 include 且没有方案内渠道 → global；
 *   - 老口径的 channel_mode=exclude 折进 exclude_channel_ids（同一个语义，选择器只有一份排除）。
 */
export function promptRuleToPickerScope(rule: PromptRuleScopeView): PolicyScope {
    const pairs = positivePairs(rule.plan_channels);
    const legacyExcluded = channelModeOf(rule) === 'exclude' ? positiveIDs(rule.channel_ids) : [];
    const excludes = promptRuleExcludes(rule);
    const global = planModeOf(rule) === 'all' && channelModeOf(rule) !== 'include' && pairs.length === 0;
    return {
        scope: global ? 'global' : 'channels',
        plan_ids: planModeOf(rule) === 'selected' ? positiveIDs(rule.plan_ids) : [],
        channel_ids: channelModeOf(rule) === 'include' ? positiveIDs(rule.channel_ids) : [],
        plan_channels: pairs,
        exclude_plan_ids: excludes.exclude_plan_ids,
        exclude_channel_ids: positiveIDs([...excludes.exclude_channel_ids, ...legacyExcluded]),
        exclude_plan_channels: excludes.exclude_plan_channels,
    };
}

/**
 * 选择器 → 规则范围字段。
 *
 * 一个维度（连同它的排除项）没被改过就原样保留老写法：老规则打开编辑器再保存时，
 * plan_mode/channel_mode 与三组排除一个字节都不变，层级与合并顺序也就不会悄悄挪位。
 * 改过的维度按选择器重写：
 *   - 全部 → plan_mode all、plan_ids []、include_no_plan false、channel_mode all、channel_ids []、plan_channels []；
 *   - 自定义 → 点名整方案才写 plan_mode=selected（与整渠道同时点名时是交集）；只点名整渠道写 all
 *     （并集，方案内渠道靠第 2 步单独命中）；落到空壳自定义时也写 selected，免得被弹回「全部」；
 *   - 三组排除永远以选择器为准。
 */
export function applyPickerScope(rule: PromptRuleScopeView, picker: PolicyScope, includeNoPlan: boolean): PromptRuleScopeFields {
    const next = normalizePolicyScope(picker);
    const derived = promptRuleToPickerScope(rule);
    // 自定义 → 全部一律按全部重写（否则看不见的包含项会留在“全部”规则里）；全部 → 自定义时，
    // 没动过的维度照旧保留，只把新勾的维度写进去。
    const dimsComparable = derived.scope === next.scope || derived.scope === 'global';
    const keepPlan = dimsComparable
        && sameIDs(derived.plan_ids, next.plan_ids)
        && samePromptRulePairs(derived.plan_channels, next.plan_channels)
        && sameIDs(derived.exclude_plan_ids, next.exclude_plan_ids)
        && samePromptRulePairs(derived.exclude_plan_channels, next.exclude_plan_channels)
        && Boolean(rule.include_no_plan) === includeNoPlan;
    const keepChannel = dimsComparable
        && sameIDs(derived.channel_ids, next.channel_ids)
        && sameIDs(derived.exclude_channel_ids, next.exclude_channel_ids);
    if (keepPlan && keepChannel) {
        const unchanged = promptRuleScopeFields(rule);
        // 「全部 → 自定义」：分段条只改 scope，七个键原样不动，所以一个维度都没变。这时必须把方案侧
        // 写成 selected（plan_ids 清空、include_no_plan 照旧），规则才会真的落到自定义范围；否则
        // promptRuleToPickerScope 又推回 global，分段条被弹回「全部」，空规则永远加不了包含项。
        // 范围有没有配齐交给保存校验（老提示语不变：selected + 空 plan_ids + 没勾没选方案的 Key 会被拦住）。
        if (derived.scope === 'global' && next.scope === 'channels') {
            return { ...unchanged, plan_mode: 'selected', plan_ids: [] };
        }
        return unchanged;
    }

    const original = promptRuleScopeFields(rule);
    const custom = next.scope === 'channels';
    const channelMode: PromptRuleChannelMode = keepChannel
        ? original.channel_mode
        : custom && next.channel_ids.length > 0 ? 'include' : 'all';
    const planIDs = keepPlan ? original.plan_ids : next.plan_ids;
    const planChannels = keepPlan ? original.plan_channels : custom ? next.plan_channels : [];
    const excludes = promptRuleExcludes(next);
    const hasExcludes = excludes.exclude_plan_ids.length > 0
        || excludes.exclude_channel_ids.length > 0
        || excludes.exclude_plan_channels.length > 0;
    // 方案侧什么时候必须写 selected：点名了整方案（要跟整渠道取交集），或者连「整渠道」都靠不上
    // （方案内渠道、只剩空壳的自定义范围）。空壳靠 selected 撑住「自定义」模式，配没配齐交给保存校验；
    // 只有排除项的规则老实回到全局（排除项单独看就是全站 + 例外）。
    const selected = custom
        && (planIDs.length > 0 || (channelMode !== 'include' && (planChannels.length > 0 || !hasExcludes)));
    return {
        plan_mode: selected ? 'selected' : 'all',
        plan_ids: selected ? planIDs : [],
        include_no_plan: selected && (keepPlan ? original.include_no_plan : includeNoPlan),
        channel_mode: channelMode,
        channel_ids: keepChannel ? original.channel_ids : channelMode === 'include' ? next.channel_ids : [],
        plan_channels: planChannels,
        ...excludes,
    };
}

/**
 * 只切「没选方案的 Key」：选择器不用动（它不在范围七键里），方案侧按选择器口径重写。
 * 方案侧是「全部」时这个开关没有意义（全部本来就含没选方案的 Key），写成 selected 反而会把
 * 有方案的 Key 全掐掉 —— 静默收窄，所以这里原地不动。
 */
export function promptRuleWithIncludeNoPlan(rule: PromptRuleScopeView, includeNoPlan: boolean): PromptRuleScopeFields {
    if (planModeOf(rule) === 'all') return promptRuleScopeFields(rule);
    return applyPickerScope(rule, promptRuleToPickerScope(rule), includeNoPlan);
}

/**
 * 层级：渠道受限（含方案内渠道）最具体，其次模型，其次方案，全开 = 全局。
 * 只有排除项的规则不算受限（少处理一点不是“更具体”），与后端 Tier 口径一致。
 */
export function promptRuleTier(rule: PromptRuleScopeView): number {
    if ((rule.channel_mode && rule.channel_mode !== 'all') || positivePairs(rule.plan_channels).length > 0) {
        return PROMPT_RULE_TIER.channel;
    }
    if (rule.model_mode === 'selected') return PROMPT_RULE_TIER.model;
    if (rule.plan_mode === 'selected') return PROMPT_RULE_TIER.plan;
    return PROMPT_RULE_TIER.global;
}

// ── 人话：卡片标签 / 一句话 / 范围摘要 ──

export type PromptRuleScopeTag = {
    kind: 'plan' | 'channel' | 'pair' | 'model' | 'audience' | 'exclude';
    label: string;
    title: string;
};

function capNames(names: string[], keep: number): string {
    if (names.length <= keep) return names.join('、');
    return `${names.slice(0, keep).join('、')} +${names.length - keep}`;
}

function planText(id: number, planNames: Map<number, string>): string {
    return planNames.get(id) ?? `方案 ${id}`;
}

function channelText(id: number, channelNames: Map<number, string>): string {
    return channelNames.get(id) ?? `#${id}`;
}

function pairText(pair: PlanChannelTarget, planNames: Map<number, string>, channelNames: Map<number, string>): string {
    return `${planText(pair.plan_id, planNames)} → ${channelText(pair.channel_id, channelNames)}`;
}

/** 排除项的说人话清单：整方案 / 整渠道 / 方案内渠道各带类型标记，同 ID 的方案与渠道不会混。 */
function excludeTexts(rule: PromptRuleScopeView, planNames: Map<number, string>, channelNames: Map<number, string>): string[] {
    const excludes = promptRuleExcludes(rule);
    return [
        ...excludes.exclude_plan_ids.map((id) => `${planText(id, planNames)} 方案`),
        ...excludes.exclude_channel_ids.map((id) => `${channelText(id, channelNames)} 渠道`),
        ...excludes.exclude_plan_channels.map((pair) => `${pairText(pair, planNames, channelNames)} 组合`),
    ];
}

/** 卡片上的范围小标签：方案 / 渠道 / 方案内渠道 / 模型 / 对谁 / 排除；长列表截断并留完整 title。 */
export function promptRuleScopeTags(
    rule: PromptRuleScopeView,
    planNames: Map<number, string>,
    channelNames: Map<number, string>,
): PromptRuleScopeTag[] {
    const tags: PromptRuleScopeTag[] = [];
    if (rule.plan_mode === 'all') {
        tags.push({ kind: 'plan', label: '所有方案', title: '所有 key（含没选方案的）都管' });
    } else {
        const ids = rule.plan_ids ?? [];
        const names = ids.map((id) => planText(id, planNames));
        if (names.length) tags.push({ kind: 'plan', label: capNames(names, 3), title: `只管这些方案：${names.join('、')}` });
        if (rule.include_no_plan) tags.push({ kind: 'plan', label: '没选方案的 Key', title: '没绑定任何方案的 API key 也管' });
    }
    if (rule.channel_mode === 'all') {
        tags.push({ kind: 'channel', label: '所有渠道', title: '按最后真正转发到的渠道算，这里全部都管' });
    } else {
        const ids = rule.channel_ids ?? [];
        const names = ids.map((id) => channelText(id, channelNames));
        const prefix = rule.channel_mode === 'include' ? '只 ' : '除 ';
        tags.push({
            kind: 'channel',
            label: `${prefix}${capNames(names, 3)}`,
            title: `${rule.channel_mode === 'include' ? '只在这些渠道生效' : '这些渠道不生效（其余都生效）'}：${names.join('、')}`,
        });
    }
    const pairs = positivePairs(rule.plan_channels);
    if (pairs.length) {
        const names = pairs.map((pair) => pairText(pair, planNames, channelNames));
        tags.push({ kind: 'pair', label: capNames(names, 3), title: `这些方案里的这个渠道单独生效：${names.join('、')}` });
    }
    const excluded = excludeTexts(rule, planNames, channelNames);
    if (excluded.length) {
        tags.push({ kind: 'exclude', label: `除 ${capNames(excluded, 3)}`, title: `这些目标不生效（排除优先）：${excluded.join('、')}` });
    }
    if (rule.model_mode === 'all') {
        tags.push({ kind: 'model', label: '所有模型', title: '所有请求模型都管' });
    } else {
        const patterns = (rule.models ?? []).map((p) => p.trim()).filter(Boolean);
        const label = patterns.length ? capNames(patterns, 3) : '没选模型';
        tags.push({ kind: 'model', label, title: `模型名逐个匹配，尾 * 通配开头（如 claude-*）：${patterns.join('、')}` });
    }
    tags.push(
        rule.audience === 'admin_only'
            ? { kind: 'audience', label: '仅管理员 Key', title: '只对管理员 API Key 发起的请求生效' }
            : { kind: 'audience', label: '所有用户', title: '普通用户和管理员 Key 的请求都生效' },
    );
    return tags;
}

/** 编辑区的一句话：这份规则的请求会怎样被加上这段文字（方案内渠道与排除项单独说清）。 */
export function promptRuleOneLineSummary(
    rule: PromptRuleScopeView,
    planNames: Map<number, string>,
    channelNames: Map<number, string>,
): string {
    const who = rule.audience === 'admin_only' ? '管理员 Key 的请求' : '所有用户的请求';
    const planIDs = rule.plan_ids ?? [];
    const channelIDs = rule.channel_ids ?? [];
    let planPart = '不管调用哪个方案';
    if (rule.plan_mode === 'selected') {
        const names = planIDs.map((id) => planText(id, planNames));
        const planTextPart = names.length ? `${names.join('、')} 方案` : '';
        if (planTextPart && rule.include_no_plan) planPart = `${planTextPart}、没选方案的 Key 的请求`;
        else if (planTextPart) planPart = planTextPart;
        else if (rule.include_no_plan) planPart = '没选方案的 Key 的请求';
        else planPart = '（还没选方案）';
    }
    let modelPart = '';
    if (rule.model_mode === 'selected') {
        const patterns = (rule.models ?? []).map((p) => p.trim()).filter(Boolean);
        modelPart = patterns.length ? `用 ${patterns.join('、')} 模型时` : '（还没选模型）';
    }
    let channelPart = '不管走哪个渠道';
    if (rule.channel_mode === 'include') {
        const names = channelIDs.map((id) => channelText(id, channelNames));
        channelPart = names.length ? `走 ${capNames(names, 3)} 渠道时` : '（还没选渠道）';
    } else if (rule.channel_mode === 'exclude') {
        const names = channelIDs.map((id) => channelText(id, channelNames));
        channelPart = names.length ? `走除 ${capNames(names, 3)} 外的渠道时` : '（还没选渠道）';
    }
    const extra: string[] = [];
    const pairs = positivePairs(rule.plan_channels);
    if (pairs.length) {
        const names = pairs.map((pair) => pairText(pair, planNames, channelNames));
        extra.push(`另含 ${capNames(names, 3)} 这些方案内渠道`);
    }
    const excluded = excludeTexts(rule, planNames, channelNames);
    if (excluded.length) extra.push(`排除 ${capNames(excluded, 3)}`);
    const extraPart = extra.map((text) => `，${text}`).join('');
    const where = rule.position === 'after' ? '后面' : '前面';
    return `${who}，${planPart}，${modelPart ? `${modelPart}，` : ''}${channelPart}${extraPart}，都在系统提示词的${where}加这段。`;
}

/**
 * 选择器下方的一行范围摘要：照选择器口径（老 exclude 已折进排除列表）如实说清
 * 「哪些方案 / 哪些渠道 / 另含哪些方案内渠道 / 排除了什么」。
 */
export function promptRuleScopeSummary(
    rule: PromptRuleScopeView,
    planNames: Map<number, string>,
    channelNames: Map<number, string>,
): string {
    const picker = promptRuleToPickerScope(rule);
    const includes: string[] = [];
    if (picker.plan_ids.length > 0) {
        includes.push(`方案 ${capNames(picker.plan_ids.map((id) => planText(id, planNames)), 3)}`);
    }
    if (Boolean(rule.include_no_plan) && planModeOf(rule) === 'selected') includes.push('没选方案的 Key');
    if (picker.channel_ids.length > 0) {
        const channels = capNames(picker.channel_ids.map((id) => channelText(id, channelNames)), 3);
        includes.push(picker.plan_ids.length > 0 ? `其中的渠道 ${channels}` : `渠道 ${channels}`);
    }
    if (picker.plan_channels.length > 0) {
        const pairs = capNames(picker.plan_channels.map((pair) => pairText(pair, planNames, channelNames)), 3);
        includes.push(includes.length > 0 ? `另含 ${pairs}` : `只有 ${pairs}`);
    }
    const excluded = excludeTexts(picker, planNames, channelNames);
    const parts = includes.length > 0 ? includes : ['所有请求'];
    parts.push(excluded.length > 0 ? `排除 ${capNames(excluded, 3)}` : '排除 无');
    return parts.join(' · ');
}

/** 方案维度是否可能同时命中（和哪些规则会同时生效用的启发式：方案内渠道也算方案侧）。 */
export function draftPlanOverlap(a: PromptRuleScopeView, b: PromptRuleScopeView): boolean {
    if (a.plan_mode === 'all' || b.plan_mode === 'all') return true;
    if (a.plan_mode !== 'selected' || b.plan_mode !== 'selected') return false;
    const idsA = a.plan_ids ?? [];
    const idsB = b.plan_ids ?? [];
    if (idsA.some((id) => idsB.includes(id))) return true;
    if (a.include_no_plan || b.include_no_plan) return true;
    const pairsA = positivePairs(a.plan_channels);
    const pairsB = positivePairs(b.plan_channels);
    return pairsA.some((pair) => pairsB.some((other) => pairKey(other) === pairKey(pair)))
        || pairsA.some((pair) => idsB.includes(pair.plan_id))
        || pairsB.some((pair) => idsA.includes(pair.plan_id));
}

/** 渠道维度是否可能同时命中（方案内渠道也算渠道侧；剩下的分支与原口径逐字一致）。 */
export function draftChannelOverlap(a: PromptRuleScopeView, b: PromptRuleScopeView): boolean {
    const idsA = a.channel_ids ?? [];
    const idsB = b.channel_ids ?? [];
    const pairsA = positivePairs(a.plan_channels);
    const pairsB = positivePairs(b.plan_channels);
    const pairHit = pairsA.some((pair) => pairsB.some((other) => other.channel_id === pair.channel_id))
        || pairsA.some((pair) => idsB.includes(pair.channel_id))
        || pairsB.some((pair) => idsA.includes(pair.channel_id));
    if (pairHit) return true;
    if (a.channel_mode === 'all' || b.channel_mode === 'all') return true;
    if (a.channel_mode === 'include' && b.channel_mode === 'include') {
        return idsA.some((id) => idsB.includes(id));
    }
    // 有 exclude 的组合：多数情况存在「不在两份名单里」的渠道；include+exclude 交集可能为空。
    if (a.channel_mode === 'include' && b.channel_mode === 'exclude') {
        return idsA.some((id) => !idsB.includes(id));
    }
    if (a.channel_mode === 'exclude' && b.channel_mode === 'include') {
        return idsB.some((id) => !idsA.includes(id));
    }
    return true;
}
