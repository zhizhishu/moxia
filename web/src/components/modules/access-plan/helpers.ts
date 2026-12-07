import type { ApiError } from '@/api/types';
import type { LLMInfo } from '@/api/endpoints/model';
import type { AccessPlan, AccessPlanRouteTarget } from '@/api/endpoints/access-plan';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { displayPriority, renumberFirst, setRotatePriority, simpleModeOf, sortByTryOrder } from './route-mode';
import { accessPlanText } from './text';
import type { RouteChannelModel } from './types';

/** 方案页只管路由：列表里每个目标带着所属规则的系统提示词（只读回显），保存时不发回去。
 *  后端整表保存也会沿用已有规则的提示词，提示词只在「提示词」页改。 */
export function withoutPromptFields(target: AccessPlanRouteTarget): AccessPlanRouteTarget {
    const { system_prompt_override: _text, prompt_override_mode: _mode, prompt_override_enabled: _enabled, ...rest } = target;
    void _text; void _mode; void _enabled;
    return rest;
}

export function apiErrorMessage(error: unknown): string | undefined {
    return (error as ApiError | undefined)?.message;
}

export function asNumber(value: string, fallback: number) {
    const next = Number(value);
    return Number.isFinite(next) ? next : fallback;
}

export function asPositiveInt(value: string, fallback: number) {
    const next = Math.trunc(Number(value));
    return Number.isFinite(next) && next > 0 ? next : fallback;
}

export function clampRoutePriority(value: number) {
    if (!Number.isFinite(value)) return 1;
    return Math.min(Number.MAX_SAFE_INTEGER, Math.max(1, Math.trunc(value)));
}

/**
 * 分流模式（后端契约）：规则对象上的 mode 是 JSON number，
 * 1 = 纯轮询 spread（所有目标并列均摊），6 = 分层轮询（目标上的数字越大越先尝试，
 * 同一个数字内继续轮询），3 = fill_first 优先填充（默认）。其他/缺省值一律视为 fill_first。
 *
 * 6 是用户 2026-09-30 定的「B 方案」：画布节点上的数字必须真的影响选路（刻意不用旧版退役过的
 * 2/4/5，避免历史库里的旧模式值被重新赋义）。纯轮询(1) 故意
 * 不看数字（拖拽序号天然唯一，当硬边界会退化成固定顺序），所以分层语义单独一档，
 * 旧规则不动、只有在管理员显式改数字或重选模式时才升级为 6。
 */
export const SPREAD_TIERED_MODE = 6;

export function isSpreadMode(mode: number | undefined | null): boolean {
    const value = Number(mode);
    return value === 1 || value === SPREAD_TIERED_MODE;
}

/** 轮询家族内部保持原本那一档：分层轮询不能因为一次保存被悄悄降级回纯轮询。 */
export function spreadModeValue(mode: number | undefined | null): 1 | 6 {
    return Number(mode) === SPREAD_TIERED_MODE ? SPREAD_TIERED_MODE : 1;
}

/** 把 mode 归一到合法值：1 / 6 / 3（默认 3）。 */
export function normalizeRouteMode(mode: number | undefined | null): 1 | 3 | 6 {
    return isSpreadMode(mode) ? spreadModeValue(mode) : 3;
}

export function normalizeSlug(value: string) {
    return value.trim().toLowerCase().replace(/\s+/g, '-');
}

export function sortedPlans(plans: AccessPlan[]) {
    return [...plans].sort((a, b) => {
        const bySort = (a.sort ?? a.id) - (b.sort ?? b.id);
        return bySort !== 0 ? bySort : a.slug.localeCompare(b.slug);
    });
}

export function planTitle(plan: AccessPlan) {
    return plan.display_name || plan.slug;
}

export function billingSourceLabel(source: AccessPlanRouteTarget['billing_model_source']) {
    const t = accessPlanText;

    switch (source ?? 'request_model') {
        case 'request_model':
            return t('routes.billingSourceRequest');
        case 'override_model':
            return t('routes.billingSourceOverride');
        case 'upstream_model':
        default:
            return t('routes.billingSourceUpstream');
    }
}

/**
 * 「都失败时」：后端 failover（旧默认）与 return_group 现在效果一样 —— 方案里的渠道都失败后，
 * 再去试其他提供同名模型、还没试过的渠道（relay.shouldReturnToOriginalGroup）；只有 none 不外溢、直接报错。
 * 所以两者显示同一句，不再出现「尝试下一个目标」这种和实际不符的说法。
 */
export function fallbackModeLabel(mode: AccessPlanRouteTarget['fallback_mode'], variant: 'select' | 'card' | 'hint' = 'select') {
    const t = accessPlanText;
    const none = mode === 'none';
    if (variant === 'card') return t(none ? 'routes.fallbackCardNone' : 'routes.fallbackCardReturnGroup');
    if (variant === 'hint') return t(none ? 'routes.fallbackNoneHint' : 'routes.fallbackReturnGroupHint');
    return t(none ? 'routes.fallbackNone' : 'routes.fallbackReturnGroup');
}

export function billingModelName(target: AccessPlanRouteTarget) {
    const source = target.billing_model_source ?? 'request_model';

    if (source === 'request_model') return cleanOneMillionModelName(target.request_model);
    if (source === 'override_model') return cleanOneMillionModelName(target.billing_model_override ?? '');
    return cleanOneMillionModelName(target.upstream_model);
}

export function isValidMultiplier(value: number): boolean {
    return Number.isFinite(value) && value > 0
        && Math.abs(Math.round(value * 10000) - value * 10000) <= 1e-6;
}

export function formatMultiplier(value: number): string {
    return String(Number(value.toFixed(8)));
}

export function sharedBillingPlanNames(plans: AccessPlan[], current: AccessPlan): string[] {
    if (!(current.billing_profile_id && current.billing_profile_id > 0)) return [];
    return plans.filter((plan) => (
        plan.id !== current.id && plan.billing_profile_id === current.billing_profile_id
    )).map(planTitle);
}

export function effectiveMultiplier(plan: AccessPlan, billingModel: string) {
    const rule = plan.billing_rules.find((item) => (
        item.enabled !== false && item.model_name.trim() === billingModel
    ));
    const defaultMultiplier = plan.default_multiplier ?? 1;
    const modelMultiplier = rule?.multiplier ?? 1;

    return {
        multiplier: defaultMultiplier * modelMultiplier,
        defaultMultiplier,
        modelMultiplier,
        hasRule: !!rule,
        source: rule ? accessPlanText('billing.modelRuleSource') : accessPlanText('billing.defaultSource'),
    };
}

/** 只读价格预览：未定价由后端 priced 真值决定，不把价库占位价格变成收费价格。 */
export function computePlanModelPricing(model: LLMInfo, plan: AccessPlan | null) {
    const base = { defaultMultiplier: 1, modelMultiplier: 1, finalMultiplier: 1, hasRule: false };
    if (!model.priced) return { ...model, priced: false, ...base };
    const effective = plan ? effectiveMultiplier(plan, cleanOneMillionModelName(model.name)) : null;
    const finalMultiplier = effective?.multiplier ?? 1;
    return {
        ...model,
        priced: true,
        input: model.input * finalMultiplier,
        output: model.output * finalMultiplier,
        cache_read: model.cache_read * finalMultiplier,
        cache_write: model.cache_write * finalMultiplier,
        per_call: (model.per_call ?? 0) * finalMultiplier,
        defaultMultiplier: effective?.defaultMultiplier ?? 1,
        modelMultiplier: effective?.modelMultiplier ?? 1,
        finalMultiplier,
        hasRule: effective?.hasRule ?? false,
    };
}

export function groupedRouteTargets(targets: AccessPlanRouteTarget[]) {
    const grouped = new Map<string, AccessPlanRouteTarget[]>();

    targets.forEach((target) => {
        const requestModel = cleanOneMillionModelName(target.request_model);
        const requestKey = requestModel.toLowerCase();
        const current = grouped.get(requestKey) ?? [];
        current.push(target);
        grouped.set(requestKey, current);
    });

    return [...grouped.entries()]
        .map(([requestKey, routeTargets]) => {
            // 数字在两档里的含义相反：优先填充 = 顺位（越小越先），分层轮询 = 层级（越大越先）。
            // 画布必须按「谁先被尝试」从上往下画，否则同一个 + 会让节点往下掉、看起来被贬到队尾，
            // 而选路其实先打它 —— 这正是审查抓到的「画布和选路对穿」。
            const rowMode = normalizeRouteMode(routeTargets.find((target) => target.mode !== undefined)?.mode);
            return {
                requestKey,
                requestModel: cleanOneMillionModelName(routeTargets[0]?.request_model ?? '') || accessPlanText('routes.unset'),
                mode: rowMode,
                // 冻结排序期间每张卡的真实顺位（见 edit-state.ts 的 applyFrozenOrder）；平时为空 = 按下标。
                ranks: undefined as number[] | undefined,
                targets: sortByTryOrder(routeTargets, rowMode),
            };
        })
        .sort((a, b) => a.requestModel.localeCompare(b.requestModel));
}

export function cleanRouteTargetModels(target: AccessPlanRouteTarget): AccessPlanRouteTarget {
    return {
        ...target,
        request_model: cleanOneMillionModelName(target.request_model),
        upstream_model: cleanOneMillionModelName(target.upstream_model),
        billing_model_override: cleanOneMillionModelName(target.billing_model_override ?? '') || undefined,
    };
}

export function channelModelKey(channelId: number, modelName: string) {
    return `${channelId}|${modelName.trim().toLowerCase()}`;
}

export function buildChannelModelIndex(channelModels: RouteChannelModel[], ready = true) {
    const byChannel = new Map<number, Set<string>>();
    const byKey = new Set<string>();

    channelModels.forEach((model) => {
        const name = cleanOneMillionModelName(model.name);
        if (!name || model.enabled === false) return;
        if (!byChannel.has(model.channel_id)) {
            byChannel.set(model.channel_id, new Set<string>());
        }
        byChannel.get(model.channel_id)?.add(name.toLowerCase());
        byKey.add(channelModelKey(model.channel_id, name));
    });

    return { byChannel, byKey, ready };
}

export function isPersistedStaleTarget(target: AccessPlanRouteTarget, index: ReturnType<typeof buildChannelModelIndex>) {
    if (!target.id) return false;
    if (!index.ready) return false;
    const channelModels = index.byChannel.get(target.channel_id);
    if (!channelModels) return true;
    const upstreamModel = cleanOneMillionModelName(target.upstream_model).toLowerCase();
    if (!upstreamModel) return false;
    return !channelModels.has(upstreamModel);
}

export function activeRouteTargets(targets: AccessPlanRouteTarget[], index: ReturnType<typeof buildChannelModelIndex>) {
    return targets.filter((target) => !isPersistedStaleTarget(target, index));
}

/** 同一条规则（同请求模型）的候选在 targets 里的下标。 */
export function ruleIndexes(targets: AccessPlanRouteTarget[], requestModel: string): number[] {
    const key = cleanOneMillionModelName(requestModel).toLowerCase();
    return targets.flatMap((target, index) => (cleanOneMillionModelName(target.request_model).toLowerCase() === key ? [index] : []));
}

/** 用 fn 改写一整条规则（fn 收到这条规则的候选、返回同样多个），其他规则原样不动。 */
export function mapRule(
    targets: AccessPlanRouteTarget[],
    requestModel: string,
    fn: (group: AccessPlanRouteTarget[]) => AccessPlanRouteTarget[],
): AccessPlanRouteTarget[] {
    const indexes = ruleIndexes(targets, requestModel);
    if (indexes.length === 0) return targets;
    const group = indexes.map((index) => targets[index]);
    const changed = fn(group);
    const byOld = new Map(group.map((target, i) => [target, changed[i]]));
    // fn 可能重新排过序：按「旧对象 → 新对象」对回去，保持 targets 里的位置不变。
    const sortedChanged = new Map<AccessPlanRouteTarget, AccessPlanRouteTarget>();
    changed.forEach((next) => {
        const old = group.find((target) => target.id !== undefined ? target.id === next.id : target.channel_id === next.channel_id && target.upstream_model === next.upstream_model);
        if (old) sortedChanged.set(old, next);
    });
    return targets.map((target, index) => (
        indexes.includes(index) ? (sortedChanged.get(target) ?? byOld.get(target) ?? target) : target
    ));
}

/**
 * 「到顶」。两种方式语义相反，分开处理：
 * - 优先：按现在的顺序把被点项挪到第一个，重编 1..N。
 * - 轮询：只把被点项的数字调到「比别的都大 1」，其余候选的数字一个都不动（同级轮流关系保留）。
 */
export function moveRouteTargetToTop(targets: AccessPlanRouteTarget[], targetIndex: number) {
    const selectedTarget = targets[targetIndex];
    if (!selectedTarget) return targets;
    return mapRule(targets, selectedTarget.request_model, (group) => {
        const mode = normalizeRouteMode(group.find((target) => target.mode !== undefined)?.mode);
        const own = group.indexOf(selectedTarget);
        if (simpleModeOf(mode) === 'rotate') {
            const maxPriority = group.reduce((max, target) => Math.max(max, displayPriority(target, mode)), 1);
            if (maxPriority >= Number.MAX_SAFE_INTEGER) return group;
            return setRotatePriority(group, own, maxPriority + 1);
        }
        const ordered = sortByTryOrder(group, mode);
        return renumberFirst([selectedTarget, ...ordered.filter((target) => target !== selectedTarget)]);
    });
}

/**
 * 分层轮询下「到顶」是否已无意义：被点项已独占最高层，或全场数字都顶到数值上限。
 * 优先填充恒为 false（它的「到顶」总能通过重编号达成）。
 */
export function isRouteTargetAtTopTier(target: AccessPlanRouteTarget, peers: AccessPlanRouteTarget[]) {
    const mode = normalizeRouteMode(peers[0]?.mode ?? target.mode);
    if (simpleModeOf(mode) !== 'rotate') return false;
    const maxPriority = peers.reduce(
        (max, item) => Math.max(max, displayPriority(item, mode)),
        1,
    );
    if (maxPriority >= Number.MAX_SAFE_INTEGER) return true;
    const own = displayPriority(target, mode);
    const sameTier = peers.filter((item) => displayPriority(item, mode) === own);
    return own === maxPriority && sameTier.length === 1;
}
