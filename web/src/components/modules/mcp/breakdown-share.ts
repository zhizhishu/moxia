/**
 * 渠道/用户费用占比。
 *
 * 分母是**全站总费用**（stats.totals.cost），不是 Top 行加起来的那一小块：
 * 只统计前 20 行时，占比会被放大成 20%、甚至每个都接近 100%。0 费用就是 0%，
 * 不给"最小 2%"这种假象；超出 100% 的脏数据按 100% 卡住。
 */
export function sharePercent(cost: number, totalCost: number): number {
    if (!Number.isFinite(cost) || !Number.isFinite(totalCost)) return 0;
    if (cost <= 0 || totalCost <= 0) return 0;
    return Math.min(100, Math.max(0, (cost / totalCost) * 100));
}
