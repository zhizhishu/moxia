'use client';

import { Button } from '@/components/ui/button';
import { auditCostDay, formatAuditCost } from './cost-series';
import { Card } from './risk-fields';
import { cloudAmount, cloudTotals, PlatformExpense, platformTotal } from './platform-expense';
import type { useRiskAuditPage } from './use-risk-audit-page';

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

export function renderRiskCost(state: RiskAuditState, options?: { defaultOpen?: boolean }) {
    const { t, costQuery, costRows, costTotals } = state;
    const ready = costQuery.isSuccess === true && Array.isArray(costQuery.data?.rows);
    const cloud = costQuery.data?.cloud;
    const hasIncomplete = costRows.some((row) => row.config_incomplete > 0);
    const format = (cost: number, unpriced: number, estimated: number) => {
        const amount = formatAuditCost(cost, unpriced, t('cost.unpriced'), estimated > 0 ? t('cost.estimated') : '');
        const total = cost === 0 && unpriced > 0 ? amount : t('cost.decisionTotal', { amount });
        return { amount, total };
    };
    const summary = costQuery.isError
        ? t('cost.loadFailed')
        : !ready
            ? t('cost.loading')
            : cloud ? platformTotal(cloud, state.locale)
            : format(costTotals.decisionsCost ?? costTotals.cost, costTotals.unpriced, costTotals.estimated).total;

    // 两种布局共用同一组值。拦截 / 警告是结果，不再累加为一次调用。
    const rows = costRows.map((row) => {
        const day = auditCostDay(row);
        const byDate = cloud?.filter(entry => entry.date === row.date);
        const legacy = format(day.decisionsCost, row.unpriced_calls, row.estimated_calls);
        const amount = byDate ? cloudAmount(cloudTotals(byDate, 'decisions'), state.locale) : legacy.amount;
        const moderation = byDate ? cloudAmount(cloudTotals(byDate, 'openai'), state.locale) : day.openai > 0 ? '—' : '$0';
        const total = byDate ? platformTotal(byDate, state.locale) : legacy.total;
        return {
            date: row.date,
            total,
            incomplete: row.config_incomplete,
            cells: [
                { label: t('cost.decisionPaid'), value: t('cost.runs', { count: day.decisions }) + ' · ' + amount, active: day.decisions > 0 },
                { label: t('cost.openaiFree'), value: t('cost.rounds', { count: day.openai }) + ' · ' + moderation, active: day.openai > 0 },
                { label: t('cost.localFree'), value: t('cost.runs', { count: day.local }) + ' · $0', active: day.local > 0 },
                { label: t('cost.colVerdict'), value: t('cost.outcomes', { blocked: day.blocked, warned: day.warned }), active: day.blocked + day.warned > 0 },
            ],
        };
    });

    return (
        <Card
            title={t('cost.title')}
            collapsible
            defaultOpen={Boolean(options?.defaultOpen || costQuery.isError || hasIncomplete)}
            summary={summary}
            footer={ready && rows.length > 0 ? t('cost.hint') : null}
        >
            {costQuery.isError ? (
                <div role="alert" className="flex flex-wrap items-center gap-2 px-4 py-4 text-sm text-destructive sm:px-6">
                    <span className="min-w-0 break-words">{t('cost.loadFailed')}</span>
                    <Button type="button" size="sm" variant="outline" className="ml-auto" disabled={costQuery.isFetching} onClick={() => void costQuery.refetch()}>{t('cost.retry')}</Button>
                </div>
            ) : !ready || !rows.length ? (
                <div className="px-4 py-8 text-center text-sm text-muted-foreground">{ready ? t('cost.empty') : t('cost.loading')}</div>
            ) : (
                <>
                    {cloud && <PlatformExpense rows={cloud} locale={state.locale} />}
                    <table aria-label={t('cost.title')} className="hidden w-full table-fixed text-right text-xs tabular-nums [overflow-wrap:anywhere] md:table lg:text-sm">
                        <thead className="text-xs text-muted-foreground">
                            <tr className="[&>th]:pb-2 [&>th]:pl-2 [&>th]:font-medium [&>th:first-child]:pl-6 [&>th:last-child]:pr-6">
                                <th scope="col" className="w-28 text-left">{t('cost.colDate')}</th>
                                <th scope="col">{t('cost.decisionColumn')}</th>
                                <th scope="col">{t('cost.openaiColumn')}</th>
                                <th scope="col">{t('cost.localColumn')}</th>
                                <th scope="col">{t('cost.colVerdict')}</th>
                                {hasIncomplete && <th scope="col">{t('cost.colIncomplete')}</th>}
                            </tr>
                        </thead>
                        <tbody>
                            {rows.map((row) => (
                                <tr key={row.date} className="[&>td]:pl-2 [&>td]:py-2 [&>td:last-child]:pr-6">
                                    <th scope="row" className="py-2 pl-6 text-left text-xs font-medium">{row.date}</th>
                                    {row.cells.map((cell) => (
                                        <td key={cell.label} className={cell.active ? 'text-foreground' : 'text-muted-foreground'}>{cell.value}</td>
                                    ))}
                                    {hasIncomplete && <td className={row.incomplete ? 'text-foreground' : 'text-muted-foreground'}>{row.incomplete}</td>}
                                </tr>
                            ))}
                        </tbody>
                    </table>
                    <ul className="divide-y divide-hairline text-xs tabular-nums [overflow-wrap:anywhere] md:hidden">
                        {rows.map((row) => (
                            <li key={row.date} className="px-4 py-4 first:pt-0">
                                <div className="flex items-baseline justify-between gap-2 font-medium">
                                    <time className="shrink-0" dateTime={row.date}>{row.date}</time>
                                    <span className="min-w-0 text-right text-sm">{row.total}</span>
                                </div>
                                <dl className="mt-4 grid grid-cols-2 gap-4">
                                    {row.cells.map((cell) => (
                                        <div key={cell.label} className="min-w-0">
                                            <dt className="text-muted-foreground">{cell.label}</dt>
                                            <dd className={cell.active ? 'mt-1 font-medium' : 'mt-1 text-muted-foreground'}>{cell.value}</dd>
                                        </div>
                                    ))}
                                    {row.incomplete > 0 && (
                                        <div className="col-span-2 flex gap-2">
                                            <dt className="text-muted-foreground">{t('cost.colIncomplete')}</dt>
                                            <dd>{row.incomplete}</dd>
                                        </div>
                                    )}
                                </dl>
                            </li>
                        ))}
                    </ul>
                </>
            )}
        </Card>
    );
}
