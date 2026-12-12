// 近 7 天微柱用的每日序列：纯函数，无运行时依赖（只有 import type），可直接 load 进测试。
//
// 口径：
//   - 以 UTC 今天为末格，向前取 days 天（旧 → 新）；
//   - 缺失的日子补 0——接口只回有数据的天，不能因此把柱子挤到左边；
//   - 窗口内没有记录 → null，调用方据此不画假柱（请求中/报错/无数据都不画）；
//   - 日期按 UTC 'YYYY-MM-DD' 解析，跨月不出错（不经过本地时区）。

import type { RequestAuditCostDay } from '@/api/endpoints/request-audit';

type CostRow = Pick<RequestAuditCostDay, 'date' | 'openai_calls' | 'decisions_calls' | 'blocked'>;

export type CostSeries = { openai: number[]; decisions: number[]; blocked: number[] };

export function formatAuditCost(cost: number, unpriced: number, noPrice: string, estimate = ''): string {
    const amount = cost > 0 ? (cost < 0.0001 ? '<$0.0001' : `$${cost.toFixed(4)}`) : unpriced > 0 ? '' : '$0';
    return [amount, unpriced > 0 ? noPrice : '', estimate].filter(Boolean).join(' · ');
}

const DAY_MS = 86400000;
const ISO_DATE = /^(\d{4})-(\d{2})-(\d{2})$/;

/** 'YYYY-MM-DD' → UTC 毫秒；格式不对（含带时间的 RFC3339）一律 null，不猜日期。 */
function utcDay(value: string): number | null {
    const match = ISO_DATE.exec(value);
    if (!match) return null;
    return Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
}

const count = (value: number) => (Number.isFinite(value) ? value : 0);

export function costSeries(rows: CostRow[], days = 7, now = new Date()): CostSeries | null {
    const anchor = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());
    let hasData = false;
    const series: CostSeries = {
        openai: Array.from({ length: days }, () => 0),
        decisions: Array.from({ length: days }, () => 0),
        blocked: Array.from({ length: days }, () => 0),
    };
    for (const row of rows) {
        const at = utcDay(row.date);
        if (at === null) continue;
        const offset = Math.round((anchor - at) / DAY_MS);
        if (offset < 0 || offset >= days) continue;
        hasData = true;
        const index = days - 1 - offset;
        series.openai[index] += count(row.openai_calls);
        series.decisions[index] += count(row.decisions_calls);
        series.blocked[index] += count(row.blocked);
    }
    return hasData ? series : null;
}
