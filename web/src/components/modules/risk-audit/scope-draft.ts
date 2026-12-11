// 审查范围（off / global / channels + 三组排除）的纯逻辑：不含 React、不含 i18n，
// 只做「读 —— 归一 —— 加/删一项 —— 生成人话摘要」，方便 npm test 直接测。
//
// 口径（用户 11-29 范围卡 + 返工第 1 轮）：
//   - 包含 = 方案 / 渠道 / 方案内渠道 三组（后端取并集）；
//   - 排除也是同样三组，**永远优先**：整方案、整渠道、方案内单渠道任一命中即不审；
//   - 标签一律用真实名称 + ID，并带类型前缀（`方案·#3`、`渠道·#12`、`方案·#3 → 渠道·#12`），
//     同一 ID 的方案与渠道不会混淆；查不到名字就只显示 ID，绝不硬编码档名。

import type { RequestAuditConfig, RequestAuditPlanChannel } from '@/api/endpoints/request-audit';

/** 三组目标集合（包含 / 排除共用同一形状）。 */
export type ScopeTargets = Pick<RequestAuditConfig, 'plan_ids' | 'channel_ids' | 'plan_channels'>;

export type ScopeRefKind = 'plan' | 'channel' | 'combo';

/** 范围里的一项：方案 / 整渠道 / 方案内渠道组合。 */
export type ScopeRef = { kind: ScopeRefKind; id: number; plan_id?: number; channel_id?: number };

/** 名称查表：只给页面已有的真实数据，不做任何默认档名。 */
export type ScopeLookups = {
    plans?: { id: number; display_name?: string; member_channel_ids?: number[] }[];
    channels?: { id: number; name?: string }[];
};

export type ScopeTranslate = (key: string, params?: Record<string, string | number | Date>) => string;

export function comboOf(planID: number, channelID: number): RequestAuditPlanChannel {
    return { plan_id: planID, channel_id: channelID };
}

export function planRef(id: number): ScopeRef {
    return { kind: 'plan', id };
}

export function channelRef(id: number): ScopeRef {
    return { kind: 'channel', id };
}

export function comboRef(pair: RequestAuditPlanChannel): ScopeRef {
    return { kind: 'combo', id: pair.channel_id, plan_id: pair.plan_id, channel_id: pair.channel_id };
}

/** 把多选控件给的字符串值收成规范 ID 列表（去重、正整数、升序）。 */
export function parseScopeIDs(values: string[]): number[] {
    const ids = values.map((value) => Number(value)).filter((id) => Number.isInteger(id) && id > 0);
    return [...new Set(ids)].sort((a, b) => a - b);
}

/** 目标集合 → 有序的项列表（方案 → 渠道 → 方案内渠道，组内升序）；缺省的字段当空。 */
export function scopeRefs(targets: Partial<ScopeTargets>): ScopeRef[] {
    return [
        ...(targets.plan_ids ?? []).map(planRef),
        ...(targets.channel_ids ?? []).map(channelRef),
        ...(targets.plan_channels ?? []).map(comboRef),
    ];
}

export function scopeTargets(config: RequestAuditConfig): ScopeTargets {
    return { plan_ids: config.plan_ids ?? [], channel_ids: config.channel_ids ?? [], plan_channels: config.plan_channels ?? [] };
}

export function scopeExcludeTargets(config: RequestAuditConfig): ScopeTargets {
    return {
        plan_ids: config.exclude_plan_ids ?? [],
        channel_ids: config.exclude_channel_ids ?? [],
        plan_channels: config.exclude_plan_channels ?? [],
    };
}

/** 写回配置：只换这三组键，别的字段（模型、规则、保留天数……）原样不动。 */
export function withScopeTargets(config: RequestAuditConfig, targets: ScopeTargets): RequestAuditConfig {
    return { ...config, plan_ids: targets.plan_ids, channel_ids: targets.channel_ids, plan_channels: targets.plan_channels };
}

export function withScopeExcludeTargets(config: RequestAuditConfig, targets: ScopeTargets): RequestAuditConfig {
    return {
        ...config,
        exclude_plan_ids: targets.plan_ids,
        exclude_channel_ids: targets.channel_ids,
        exclude_plan_channels: targets.plan_channels,
    };
}

function toggleID(list: number[], id: number): number[] {
    return list.includes(id) ? list.filter((item) => item !== id) : [...list, id].sort((a, b) => a - b);
}

function toggleCombo(list: RequestAuditPlanChannel[], pair: RequestAuditPlanChannel): RequestAuditPlanChannel[] {
    const same = (item: RequestAuditPlanChannel) => item.plan_id === pair.plan_id && item.channel_id === pair.channel_id;
    return list.some(same)
        ? list.filter((item) => !same(item))
        : [...list, pair].sort((a, b) => a.plan_id - b.plan_id || a.channel_id - b.channel_id);
}

/** 加/删一项（同一项再点一次就移除）：幂等、去重、保持升序；各路互不影响（改一档不擦别的档的 pair）。 */
export function toggleScopeTarget(targets: ScopeTargets, ref: ScopeRef): ScopeTargets {
    if (ref.kind === 'plan') return { ...targets, plan_ids: toggleID(targets.plan_ids, ref.id) };
    if (ref.kind === 'channel') return { ...targets, channel_ids: toggleID(targets.channel_ids, ref.id) };
    return { ...targets, plan_channels: toggleCombo(targets.plan_channels, comboOf(ref.plan_id ?? 0, ref.channel_id ?? 0)) };
}

/** 两项是否同一个目标（combo 还要同 plan）：同 ID 的方案与渠道不算同一项。 */
export function sameScopeRef(a: ScopeRef, b: ScopeRef): boolean {
    if (a.kind !== b.kind || a.id !== b.id) return false;
    return a.kind !== 'combo' || (a.plan_id === b.plan_id && a.channel_id === b.channel_id);
}

export function scopeHasTarget(targets: ScopeTargets, ref: ScopeRef): boolean {
    return scopeRefs(targets).some((item) => sameScopeRef(item, ref));
}

/**
 * 选择器专用：只加不减（已经存在就原样返回）。删除只走药丸——
 * 否则「同一个 pair 再选一次」会走 toggle 被静默删掉。
 */
export function addScopeTarget(targets: ScopeTargets, ref: ScopeRef): ScopeTargets {
    return scopeHasTarget(targets, ref) ? targets : toggleScopeTarget(targets, ref);
}

function channelName(id: number, channels: ScopeLookups['channels'] = []): string {
    return (channels.find((channel) => channel.id === id)?.name ?? '').trim();
}

function planName(id: number, plans: ScopeLookups['plans'] = []): string {
    return (plans.find((plan) => plan.id === id)?.display_name ?? '').trim();
}

/** 渠道标签：`#12 渠道名`；名字为空/查不到就只显示 `#12`（不编名字）。 */
export function channelLabel(id: number, channels: ScopeLookups['channels'] = []): string {
    const name = channelName(id, channels);
    return name ? `#${id} ${name}` : `#${id}`;
}

/** 方案标签：`#3 方案名`；同上，查不到名字就只显示 ID。 */
export function planLabel(id: number, plans: ScopeLookups['plans'] = []): string {
    const name = planName(id, plans);
    return name ? `#${id} ${name}` : `#${id}`;
}

/** 带类型前缀的标签：`方案·#3 名称` / `渠道·#12 名称` / `方案·#3 名称 → 渠道·#12 名称`。 */
export function refLabel(t: ScopeTranslate, ref: ScopeRef, lookups: ScopeLookups = {}): string {
    const planType = t('scope.planTitle');
    const channelType = t('scope.channelTitle');
    if (ref.kind === 'plan') return `${planType}·${planLabel(ref.id, lookups.plans)}`;
    if (ref.kind === 'channel') return `${channelType}·${channelLabel(ref.id, lookups.channels)}`;
    return `${planType}·${planLabel(ref.plan_id ?? 0, lookups.plans)} → ${channelType}·${channelLabel(ref.channel_id ?? 0, lookups.channels)}`;
}

export function refsLabel(t: ScopeTranslate, refs: ScopeRef[], lookups: ScopeLookups = {}): string {
    return refs.map((ref) => refLabel(t, ref, lookups)).join(', ');
}

/** 芯片的一段：类型 / `#id` / 真实名称（name 为空表示查不到，不编名字）。 */
export type ScopeRefPart = { kind: string; id: string; name: string };

/** 芯片用的结构化标签：单段照旧，combo 拆成「方案 → 渠道」两段；名字一律取自真实查表。 */
export function refParts(t: ScopeTranslate, ref: ScopeRef, lookups: ScopeLookups = {}): ScopeRefPart[] {
    const plan = (id: number): ScopeRefPart => ({ kind: t('scope.planTitle'), id: `#${id}`, name: planName(id, lookups.plans) });
    const channel = (id: number): ScopeRefPart => ({ kind: t('scope.channelTitle'), id: `#${id}`, name: channelName(id, lookups.channels) });
    if (ref.kind === 'plan') return [plan(ref.id)];
    if (ref.kind === 'channel') return [channel(ref.id)];
    return [plan(ref.plan_id ?? 0), channel(ref.channel_id ?? 0)];
}

/**
 * 这一项是否被排除覆盖（排除优先的真实口径）：
 * 方案项看 exclude_plan_ids；渠道项看 exclude_channel_ids；方案内渠道只要被「整方案」「整渠道」
 * 或「同名 pair」任一层排除就算已排除——不然页面上会出现「显示已排除但其实会审」的假标签。
 */
export function refExcluded(ref: ScopeRef, excludes: ScopeTargets): boolean {
    const excludedPlans = excludes.plan_ids ?? [];
    const excludedChannels = excludes.channel_ids ?? [];
    if (ref.kind === 'plan') return excludedPlans.includes(ref.id);
    if (ref.kind === 'channel') return excludedChannels.includes(ref.id);
    const planID = ref.plan_id ?? 0;
    const channelID = ref.channel_id ?? 0;
    if (excludedPlans.includes(planID) || excludedChannels.includes(channelID)) return true;
    return (excludes.plan_channels ?? []).some((pair) => pair.plan_id === planID && pair.channel_id === channelID);
}

/**
 * 显式「包含」是否被排除完全覆盖（整方案 / 整渠道 / 同名 pair 都在 refExcluded 里判）：
 * 只用于展示与「是否生效」的徽标，不查全站、不挡保存。
 */
export function scopeFullyExcluded(config: RequestAuditConfig): boolean {
    if (config.scope !== 'channels') return false;
    const includes = scopeRefs(scopeTargets(config));
    if (includes.length === 0) return false;
    const excludes = scopeExcludeTargets(config);
    return includes.every((ref) => refExcluded(ref, excludes));
}

/**
 * 「方案内渠道」的候选顺序：同方案成员渠道优先，其余真实渠道跟在后面（auto_sync 或成员为空的方案
 * 也能直接选任意真实渠道）；不构造方案 × 渠道的笛卡尔积。
 */
export function orderedComboChannels<T extends { id: number }>(channels: T[] = [], plan?: { member_channel_ids?: number[] }): T[] {
    const members = new Set(plan?.member_channel_ids ?? []);
    return [...channels].sort((a, b) => Number(members.has(b.id)) - Number(members.has(a.id)) || a.id - b.id);
}

/**
 * 一句话范围摘要（草稿预览用）：必须列出包含与排除的真实名字/ID——
 * 只说「排除 n 个」等于让人去数，尤其组合模式下看不出具体例外。
 */
export function scopePreviewText(t: ScopeTranslate, config: RequestAuditConfig, lookups: ScopeLookups = {}): string {
    const includes = scopeRefs(scopeTargets(config));
    const excludes = scopeRefs(scopeExcludeTargets(config));
    if (config.scope === 'off') return t('scope.previewOff');
    const excluded = excludes.length > 0 ? refsLabel(t, excludes, lookups) : t('scope.noExcludes');
    if (config.scope === 'global') return t('scope.previewGlobal', { excluded });
    if (includes.length === 0) return t('scope.previewEmpty');
    return t('scope.previewChannels', { names: refsLabel(t, includes, lookups), excluded });
}

/** 「排除优先」提示：global 与指定目标两种模式都要写清楚（off 没有排除可言）。 */
export function showsExcludePriority(config: RequestAuditConfig): boolean {
    return config.scope !== 'off';
}
