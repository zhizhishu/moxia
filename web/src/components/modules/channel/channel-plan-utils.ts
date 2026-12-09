// 相对导入而不是 '@/api/...' 别名：这一层会被 track7 里「真加载渠道页」的用例连带加载，
// 那条路径上没有别名替身（load-typescript 对非相对标识符走真实 require），别改回别名。
import { normalizePlanIds } from '../../../api/endpoints/channel/hooks/types';

/**
 * 渠道 × 方案绑定的纯函数层：零 React、零副作用，卡片徽章与后续表单共用同一套口径。
 *
 * 真值方向：
 * - 渠道侧：后端把 access_plan_channels 投影成 `access_plan_ids`（升序去重，[] = 没绑）。
 * - 方案侧：`member_channel_ids` 是这一档显式勾选的成员渠道（升序数组，永不为 nil）。
 *
 * 归一化实现放在 api 层（列表 select 先用它），这里只转出同一个函数，
 * 依赖方向始终是「组件 → api」，不会反过来。
 *
 * 渠道页筛选条（'all' / 'unbound' / 某一档 ID）也落在这层：matchesChannelPlanFilter 与
 * countChannelsByPlanFilter 都复用上面的解算口径，不另立第二套判定。
 */

/** 方案侧的结构化投影：只吃展示要的那几个字段，不绑死 AccessPlan。 */
export type ChannelPlanLike = {
    id: number;
    slug?: string | null;
    display_name?: string | null;
    enabled?: boolean | null;
    sort?: number | null;
    member_channel_ids?: readonly number[] | null;
};

/** 渠道侧的结构化投影：id 用于成员反查，access_plan_ids 是新后端的主口径。 */
export type ChannelPlanSource = {
    id: number;
    access_plan_ids?: readonly number[] | null;
};

/** 卡片徽章要的一行：方案 ID + 文案 + 该档是否启用。 */
export type ChannelBoundPlan = {
    id: number;
    label: string;
    enabled: boolean;
};

export { normalizePlanIds };

/**
 * 判定两组方案 ID 是否「归一化后相等」：顺序、重复、null/undefined 都不算差异，
 * 表单 dirty 判定用它，避免把 [2,1] 和 [1,2] 当成改过。
 */
export function samePlanIds(
    left: readonly number[] | null | undefined,
    right: readonly number[] | null | undefined,
): boolean {
    const a = normalizePlanIds(left);
    const b = normalizePlanIds(right);
    return a.length === b.length && a.every((id, index) => id === b[index]);
}

/**
 * 展示排序：按 `sort ?? 0` 升序，同档再按 id 升序。始终返回副本，改不到传进来的数组。
 */
export function sortAccessPlansForDisplay<T extends ChannelPlanLike>(
    plans: readonly T[] | null | undefined,
): T[] {
    return [...(plans ?? [])].sort((a, b) => (a.sort ?? 0) - (b.sort ?? 0) || a.id - b.id);
}

/**
 * 解算某个渠道绑定了哪些方案（按展示顺序）。
 *
 * 主口径：渠道自己的 `access_plan_ids`——后端明确给了（哪怕是 [] 或 null）就以它为准，没有就是没绑。
 * 兜底：只有这个字段整块缺失（undefined）时才退回按方案的 member_channel_ids 反查成员。
 * 注意 useChannelList 的 select 会先用 normalizePlanIds 把缺失归一成 []，所以列表里的渠道
 * 永远带着数组、不会走到这条分支；它只服务没经过列表 select 的裸渠道对象（手工 props / 表单草稿）。
 * 方案列表没加载 / 为空时解出来的是空数组，由调用方用 plansLoaded 区分「还没拉到」和「真的没绑」。
 */
export function resolveChannelBoundPlans(
    channel: ChannelPlanSource,
    plans: readonly ChannelPlanLike[] | null | undefined,
): ChannelBoundPlan[] {
    const ordered = sortAccessPlansForDisplay(plans);
    if (channel.access_plan_ids !== undefined) {
        const bound = new Set(normalizePlanIds(channel.access_plan_ids));
        return ordered.filter((plan) => bound.has(plan.id)).map(toBoundPlan);
    }
    return ordered
        .filter((plan) => normalizePlanIds(plan.member_channel_ids).includes(channel.id))
        .map(toBoundPlan);
}

function toBoundPlan(plan: ChannelPlanLike): ChannelBoundPlan {
    return {
        id: plan.id,
        // 显示名优先（去掉两端空白），没有就退回 slug。
        label: plan.display_name?.trim() || plan.slug || '',
        // 结构性类型里 enabled 可能缺；缺省按「启用」显示，与 AccessPlan.enabled 的默认值一致。
        enabled: plan.enabled !== false,
    };
}

/** 渠道页方案筛选条的值：'all' = 不筛、「unbound」= 只留没绑任何档的渠道、number = 某一档方案 ID。 */
export type ChannelPlanFilter = 'all' | 'unbound' | number;

/**
 * 渠道是否命中方案筛选。判定与卡片徽章同源（resolveChannelBoundPlans）：
 * - 'all' 谁都能过；'unbound' 只看解算结果是不是空；
 * - 选中某一档时，先看这个 ID 还在不在清单里：不在（方案被删了 / 清单还没拉到）就视同 'all'，
 *   连解算都省了，失效的筛选值不许把整页刷成空。
 * 排序只由 resolveChannelBoundPlans 做一次，这里不再先排一遍。
 */
export function matchesChannelPlanFilter(
    channel: ChannelPlanSource,
    filter: ChannelPlanFilter,
    plans: readonly ChannelPlanLike[] | null | undefined,
): boolean {
    if (filter === 'all') return true;
    if (filter !== 'unbound' && !(plans ?? []).some((plan) => plan.id === filter)) return true;
    const bound = resolveChannelBoundPlans(channel, plans);
    return filter === 'unbound' ? bound.length === 0 : bound.some((plan) => plan.id === filter);
}

/** 筛选条要的计数：all = 底集大小、unbound = 没绑任何档的数量、byPlan = 每档一条（含 0）。 */
export type ChannelPlanCounts = {
    all: number;
    unbound: number;
    byPlan: Map<number, number>;
};

/**
 * 单遍统计筛选条计数：每个渠道只解算一次绑定关系（排序交给解算本身，这里不为 UI 再排一遍）。
 * 一个渠道绑了多档就进多个桶（桶之间不互斥，所以各桶加起来可以大于 all）；
 * 停用的方案照样计数——这里数的是「这一档下面挂了几个渠道」，不是「这档还能不能卖」。
 * byPlan 里每个方案都有一条（没渠道绑的就是 0），筛选条才能把 0 档也画出来并禁用；
 * Map 的插入顺序不重要，页面是拿方案 ID 取的。
 */
export function countChannelsByPlanFilter(
    channels: readonly ChannelPlanSource[] | null | undefined,
    plans: readonly ChannelPlanLike[] | null | undefined,
): ChannelPlanCounts {
    const byPlan = new Map<number, number>();
    for (const plan of plans ?? []) byPlan.set(plan.id, 0);
    let all = 0;
    let unbound = 0;
    for (const channel of channels ?? []) {
        all += 1;
        const bound = resolveChannelBoundPlans(channel, plans);
        if (bound.length === 0) unbound += 1;
        for (const plan of bound) byPlan.set(plan.id, (byPlan.get(plan.id) ?? 0) + 1);
    }
    return { all, unbound, byPlan };
}
