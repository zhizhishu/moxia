import type { AuditCloudUsage } from '@/api/endpoints/request-audit-contract';
import { formatAuditCost } from './cost-series';
import { normalizePresetLocale } from './rule-presets';

const copy = {
    zh_hans: {
        openai: '通用审查', decisions: '意图决策', rounds: '轮次', calls: '请求尝试', cache: '缓存命中',
        input: '输入', output: '输出', blocked: '拦截', unknown: '费用不全', noPrice: '缺单价',
        estimated: '含估算', history: '旧记录仅有轮次', models: '按模型查看', unnamed: '未记录模型',
        noUsage: '未返回用量', partial: '部分用量缺失', total: '平台费用',
    },
    zh_hant: {
        openai: '通用審查', decisions: '意圖決策', rounds: '輪次', calls: '請求嘗試', cache: '快取命中',
        input: '輸入', output: '輸出', blocked: '攔截', unknown: '費用不全', noPrice: '缺單價',
        estimated: '含估算', history: '舊記錄僅有輪次', models: '按模型查看', unnamed: '未記錄模型',
        noUsage: '未回傳用量', partial: '部分用量缺失', total: '平台費用',
    },
    en: {
        openai: 'Moderation', decisions: 'Decisions', rounds: 'Rounds', calls: 'Attempts', cache: 'Cache hits',
        input: 'Input', output: 'Output', blocked: 'Blocked', unknown: 'Incomplete cost', noPrice: 'No price',
        estimated: 'Includes estimates', history: 'Older rounds lack attempt counts', models: 'By model', unnamed: 'Model not recorded',
        noUsage: 'No usage reported', partial: 'Partial usage', total: 'Platform cost',
    },
};

const fields = ['rounds', 'dispatches', 'legacy_rounds', 'cache_hits', 'input_tokens', 'output_tokens', 'missing_usage_calls',
    'estimated_rounds', 'unknown_rounds', 'unpriced_rounds', 'blocked', 'cost', 'estimated_cost'] as const;
type Totals = Pick<AuditCloudUsage, typeof fields[number]>;

export function cloudTotals(rows: AuditCloudUsage[], method?: AuditCloudUsage['method']): Totals {
    const totals = Object.fromEntries(fields.map(key => [key, 0])) as Totals;
    for (const row of rows) {
        if (method && row.method !== method) continue;
        for (const key of fields) totals[key] += row[key] ?? 0;
    }
    return totals;
}

export function cloudAmount(data: Totals, locale: string) {
    const t = copy[normalizePresetLocale(locale)];
    const missing = data.unpriced_rounds > 0 || data.unknown_rounds > 0;
    return [
        missing && data.cost === 0 ? '' : formatAuditCost(data.cost, 0, ''),
        data.estimated_rounds > 0 && t.estimated,
        data.unpriced_rounds > 0 && t.noPrice,
        data.unknown_rounds > 0 && t.unknown,
    ].filter(Boolean).join(' · ');
}

export function platformTotal(rows: AuditCloudUsage[], locale: string) {
    return copy[normalizePresetLocale(locale)].total + ' ' + cloudAmount(cloudTotals(rows), locale);
}

function Stage({ method, rows, locale }: { method: AuditCloudUsage['method']; rows: AuditCloudUsage[]; locale: string }) {
    const t = copy[normalizePresetLocale(locale)];
    const selected = rows.filter(row => row.method === method);
    const totals = cloudTotals(selected);
    const models = new Map<string, AuditCloudUsage[]>();
    for (const row of selected) {
        const group = models.get(row.model) ?? [];
        group.push(row);
        models.set(row.model, group);
    }
    const count = (v: number) => v.toLocaleString('en-US');
    const attempts = (v: Totals) => v.legacy_rounds ? (v.dispatches ? '≥ ' + count(v.dispatches) : '—') : count(v.dispatches);
    const missingAll = (v: Totals) => v.rounds > 0 && !v.input_tokens && !v.output_tokens && (v.missing_usage_calls > 0 || v.unknown_rounds > 0);
    const label = cloudAmount(totals, locale);
    const amountKnown = totals.cost > 0 || (!totals.unpriced_rounds && !totals.unknown_rounds);
    const cost = amountKnown ? formatAuditCost(totals.cost, 0, '') : '—';
    const notes = amountKnown ? label.slice(cost.length).replace(/^ · /, '') : label;
    const metrics = [
        [t.rounds, count(totals.rounds)], [t.calls, attempts(totals)], [t.cache, count(totals.cache_hits)],
        [t.input, missingAll(totals) ? '—' : count(totals.input_tokens)],
        [t.output, missingAll(totals) ? '—' : count(totals.output_tokens)], [t.blocked, count(totals.blocked)],
    ];
    return (
        <section aria-label={t[method]} className="flex min-w-0 flex-col py-3 first:pt-0 last:pb-0 md:py-0 md:first:pr-6 md:last:pl-6">
            <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
                <h3 className="text-sm font-semibold">{t[method]}</h3>
                <span className="min-w-0 text-base font-semibold tabular-nums [overflow-wrap:anywhere]">{cost}</span>
            </div>
            <dl className="mt-3 grid min-w-0 grid-cols-3 gap-x-2 gap-y-2 text-xs">
                {metrics.map(([name, value]) => <div key={name} className="min-w-0">
                    <dt className="text-muted-foreground [overflow-wrap:anywhere]">{name}</dt>
                    <dd className="mt-1 text-sm font-medium tabular-nums [overflow-wrap:anywhere]">{value}</dd>
                </div>)}
            </dl>
            {(notes || totals.missing_usage_calls > 0 || totals.legacy_rounds > 0) && (
                <p className="mt-3 text-xs leading-5 text-muted-foreground">{[
                    notes,
                    totals.legacy_rounds > 0 && t.history,
                    totals.missing_usage_calls > 0 && (missingAll(totals) ? t.noUsage : t.partial),
                ].filter(Boolean).join(' · ')}</p>
            )}
            {models.size > 0 && <details className="mt-auto min-w-0 pt-1">
                <summary className="cursor-pointer py-2 text-sm font-medium text-primary max-md:min-h-11">{t.models} ({models.size})</summary>
                <ul className="divide-y divide-hairline">
                    {Array.from(models, ([name, entries]) => {
                        const m = cloudTotals(entries);
                        return <li key={name} className="min-w-0 py-2 text-xs leading-5 [overflow-wrap:anywhere]">
                            <div className="flex min-w-0 flex-wrap justify-between gap-x-2 font-medium">
                                <span>{name || t.unnamed}</span><span>{cloudAmount(m, locale)}</span>
                            </div>
                            <span className="text-muted-foreground">{t.calls} {attempts(m)} · {t.cache} {count(m.cache_hits)} · {missingAll(m) ? t.noUsage : t.input + ' ' + count(m.input_tokens) + ' / ' + t.output + ' ' + count(m.output_tokens)}</span>
                        </li>;
                    })}
                </ul>
            </details>}
        </section>
    );
}

export function PlatformExpense({ rows, locale }: { rows: AuditCloudUsage[]; locale: string }) {
    return <div className="mx-4 mb-4 grid min-w-0 gap-0 divide-y divide-hairline border-b border-hairline pb-2 sm:mx-6 md:grid-cols-2 md:divide-x md:divide-y-0">
        <Stage rows={rows} method="openai" locale={locale} />
        <Stage rows={rows} method="decisions" locale={locale} />
    </div>;
}
