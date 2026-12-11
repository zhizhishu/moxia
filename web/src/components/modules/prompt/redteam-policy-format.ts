// 破甲实验「模拟方案」的纯格式化层：零 React、零 i18n、零导入，
// load-typescript 可以直接摊平测试（文案由调用方的 t 决定，这里只出材料）。

/** 提示词来源：去空、去重、保持后端给的顺序（顺序就是命中顺序）。 */
export function sourceTags(list: readonly string[] | null | undefined): string[] {
    const seen = new Set<string>();
    for (const raw of list ?? []) {
        const tag = (raw ?? '').trim();
        if (tag) seen.add(tag);
    }
    return [...seen];
}

/** 一行状态里最多放几个来源名：超出用省略号收尾，空清单给空串（调用方据此不再拼括号）。 */
export function sourceText(list: readonly string[] | null | undefined, max = 2): string {
    const tags = sourceTags(list);
    if (!tags.length) return '';
    const shown = tags.slice(0, Math.max(1, max));
    return tags.length > shown.length ? `${shown.join(', ')}…` : shown.join(', ');
}

/** 历史行徽章：plan_id 为 0/缺失 = 仅渠道（「仅渠道」这个词由调用方的 t 给）。 */
export function runPlanBadge(planId?: number, planName?: string): { channelOnly: boolean; label: string } {
    const id = Math.trunc(planId ?? 0);
    if (!(id > 0)) return { channelOnly: true, label: '' };
    return { channelOnly: false, label: (planName ?? '').trim() || `#${id}` };
}

/** 方案下拉的字符串值 → plan_id：空/非法一律 0（仅渠道），绝不让 NaN 流进请求。 */
export function planIDFromValue(value: string): number {
    const id = Number.parseInt(value, 10);
    return Number.isFinite(id) && id > 0 ? id : 0;
}
