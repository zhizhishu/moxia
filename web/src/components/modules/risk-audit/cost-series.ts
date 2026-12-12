// 近 7 天微柱用的每日序列：纯函数，无运行时依赖（只有 import type），可直接 load 进测试。
//
// 口径：
//   - 以 rows 里**最新**的日期为锚，向前取 days 天（旧 → 新，最后一根是最新一天）；
//   - 缺失的日子补 0——接口只回有数据的天，不能因此把柱子挤到左边；
//   - 一行可解析日期都没有 → null，调用方据此不画假柱（请求中/报错/无数据都不画）；
//   - 日期按 UTC 'YYYY-MM-DD' 解析，跨月不出错（不经过本地时区）。

import type { RequestAuditCostDay } from '@/api/endpoints/request-audit';

type CostRow = Pick<RequestAuditCostDay, 'date' | 'openai_calls' | 'decisions_calls' | 'blocked'>;

export type CostSeries = { openai: number[]; decisions: number[]; blocked: number[] };

export function formatAuditCost(cost: number, unpriced: number, noPrice: string): string {
    if (!(cost > 0)) return unpriced > 0 ? noPrice : '$0';
    const amount = cost < 0.0001 ? '<$0.0001' : `$${cost.toFixed(4)}`;
    return unpriced > 0 ? `${amount} · ${noPrice}` : amount;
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

export function costSeries(rows: CostRow[], days = 7): CostSeries | null {
    const dated: { at: number; row: CostRow }[] = [];
    for (const row of rows) {
        const at = utcDay(row.date);
        if (at !== null) dated.push({ at, row });
    }
    if (dated.length === 0) return null;
    const anchor = Math.max(...dated.map((item) => item.at));
    const series: CostSeries = {
        openai: Array.from({ length: days }, () => 0),
        decisions: Array.from({ length: days }, () => 0),
        blocked: Array.from({ length: days }, () => 0),
    };
    for (const { at, row } of dated) {
        const offset = Math.round((anchor - at) / DAY_MS);
        if (offset < 0 || offset >= days) continue;
        const index = days - 1 - offset;
        series.openai[index] += count(row.openai_calls);
        series.decisions[index] += count(row.decisions_calls);
        series.blocked[index] += count(row.blocked);
    }
    return series;
}
