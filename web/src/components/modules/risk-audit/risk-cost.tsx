'use client';

import { Card } from './risk-fields';
import { formatAuditCost } from './cost-series';
import { Button } from '@/components/ui/button';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

// ⑥ 近 7 天按日统计：顶部总览卡已展示 7 天汇总数字，这里不再重复摆四张大瓷砖，
// 专注展示按天明细（桌面表格 + 手机卡片，零横向溢出）。
export function renderRiskCost(state: RiskAuditState) {
    const { t, costQuery, costRows, costTotals } = state;
    // 数值 0 只是「没发生」，不给前景强调；有数才用前景色（数字本身一个不改）。
    const tone = (value: number) => (value === 0 ? 'text-muted-foreground' : 'text-foreground');
    // 只有「请求成功且真的拿到了 rows 数组」才算有数据：请求中 / 报错 / 缺数据都显示加载或失败态，不拿 0 冒充。
    const costReady = costQuery.isSuccess === true && Array.isArray(costQuery.data?.rows);
    // 正常态默认收起（头部给 7 天紧凑统计），报错或存在「配置不完整」计数时默认展开方便排查与重试。
    const hasConfigIncomplete = costRows.some((row) => row.config_incomplete > 0);
    const costSummary = costQuery.isError
        ? t('cost.loadFailed')
        : !costReady
            ? t('cost.loading')
            : formatAuditCost(costTotals.cost, costTotals.unpriced, t('cost.unpriced'), costTotals.estimated > 0 ? t('cost.estimated') : '');
    return (
        <div className="min-w-0 max-w-full overflow-hidden">
            <Card title={t('cost.title')} collapsible defaultOpen={Boolean(costQuery.isError || hasConfigIncomplete)} summary={costSummary} footer={<span className="min-w-0 max-w-full break-words">{t('cost.hint')}</span>}>
                {costQuery.isError ? (
                    <div role="alert" className="flex min-w-0 max-w-full flex-wrap items-center gap-2 px-4 py-4 text-sm text-destructive sm:px-6">
                        <span className="min-w-0 break-words">{t('cost.loadFailed')}</span>
                        <Button type="button" size="sm" variant="outline" className="ml-auto" disabled={costQuery.isFetching} onClick={() => void costQuery.refetch()}>{t('cost.retry')}</Button>
                    </div>
                ) : (<>
                    {/* 桌面（md+）：按日明细表，自己的横滚容器不撑宽卡片。 */}
                    <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto md:block">
                        <table className="w-full text-sm">
                            <thead>
                                <tr className="border-b border-hairline text-left text-xs text-muted-foreground">
                                    <th className="py-2 pl-4 pr-2 font-medium sm:pl-6">{t('cost.colDate')}</th>
                                    <th className="w-[112px] px-2 py-2 text-right font-medium" title={t('cost.costZeroTip')}>{t('cost.colOpenai')} · $0</th>
                                    <th className="w-[112px] px-2 py-2 text-right font-medium">{t('cost.colDecisions')}</th>
                                    <th className="w-[96px] px-2 py-2 text-right font-medium">{t('cost.colLocal')}</th>
                                    <th className="w-[104px] px-2 py-2 text-right font-medium">{t('cost.colIncomplete')}</th>
                                    <th className="w-[96px] px-2 py-2 text-right font-medium">{t('cost.colBlocked')}</th>
                                    <th className="w-[96px] py-2 pl-2 pr-4 text-right font-medium sm:pr-6">{t('cost.colCost')}</th>
                                </tr>
                            </thead>
                            <tbody>
                                {!costReady ? (
                                    <tr>
                                        <td colSpan={7} className="px-4 py-8 text-center text-sm text-muted-foreground sm:px-6">{t('cost.loading')}</td>
                                    </tr>
                                ) : costRows.length === 0 ? (
                                    <tr>
                                        <td colSpan={7} className="px-4 py-8 text-center text-sm text-muted-foreground sm:px-6">{t('cost.empty')}</td>
                                    </tr>
                                ) : costRows.map((row) => (
                                    <tr key={row.date} className="border-b border-hairline last:border-b-0">
                                        <td className="py-2 pl-4 pr-2 text-xs tabular-nums sm:pl-6">{row.date}</td>
                                        <td className={`px-2 py-2 text-right text-sm tabular-nums ${tone(row.openai_calls)}`}>{row.openai_calls}</td>
                                        <td className={`px-2 py-2 text-right text-sm tabular-nums ${tone(row.decisions_calls)}`}>{row.decisions_calls}</td>
                                        <td className={`px-2 py-2 text-right text-sm tabular-nums ${tone(row.local_runs)}`}>{row.local_runs}</td>
                                        <td className={`px-2 py-2 text-right text-sm tabular-nums ${tone(row.config_incomplete)}`}>{row.config_incomplete}</td>
                                        <td className={`px-2 py-2 text-right text-sm tabular-nums ${tone(row.blocked)}`}>{row.blocked}</td>
                                        <td className="whitespace-nowrap py-2 pl-2 pr-4 text-right tabular-nums sm:pr-6">{formatAuditCost(row.cost, row.unpriced_calls, t('cost.unpriced'), row.estimated_calls > 0 ? t('cost.estimated') : '')}</td>
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    </div>

                    {/* 手机（<md）：按日卡片，4 列网格、零横向滚动。 */}
                    <div className="md:hidden">
                        {!costReady ? (
                            <div className="px-4 py-8 text-center text-sm text-muted-foreground">{t('cost.loading')}</div>
                        ) : costRows.length === 0 ? (
                            <div className="px-4 py-8 text-center text-sm text-muted-foreground">{t('cost.empty')}</div>
                        ) : (
                            <ul className="divide-y divide-hairline">
                                {costRows.map((row) => (
                                    <li key={row.date} className="min-w-0 max-w-full px-4 py-4">
                                        <div className="flex min-w-0 items-center justify-between gap-2">
                                            <span className="text-xs font-medium tabular-nums text-foreground">{row.date}</span>
                                            <span className="min-w-0 text-right text-sm font-medium tabular-nums [overflow-wrap:anywhere]">{formatAuditCost(row.cost, row.unpriced_calls, t('cost.unpriced'), row.estimated_calls > 0 ? t('cost.estimated') : '')}</span>
                                        </div>
                                        <dl className="mt-2 grid min-w-0 grid-cols-4 gap-2 text-xs">
                                            <div className="col-span-2 min-w-0"><dt className="text-[11px] text-muted-foreground">{t('cost.colOpenai')} · $0</dt><dd className={`tabular-nums font-medium ${tone(row.openai_calls)}`}>{row.openai_calls}</dd></div>
                                            <div className="col-span-2 min-w-0"><dt className="text-[11px] text-muted-foreground">{t('cost.colDecisions')}</dt><dd className={`tabular-nums font-medium ${tone(row.decisions_calls)}`}>{row.decisions_calls}</dd></div>
                                            <div className="col-span-2 min-w-0"><dt className="text-[11px] text-muted-foreground">{t('cost.colLocal')}</dt><dd className={`tabular-nums font-medium ${tone(row.local_runs)}`}>{row.local_runs}</dd></div>
                                            <div className="col-span-2 min-w-0"><dt className="text-[11px] text-muted-foreground">{t('cost.colBlocked')}</dt><dd className={`tabular-nums font-medium ${tone(row.blocked)}`}>{row.blocked}</dd></div>
                                            {row.config_incomplete > 0 ? (
                                                <div className="col-span-4 min-w-0"><dt className="text-[11px] text-muted-foreground">{t('cost.colIncomplete')}</dt><dd className={`tabular-nums font-medium ${tone(row.config_incomplete)}`}>{row.config_incomplete}</dd></div>
                                            ) : null}
                                        </dl>
                                    </li>
                                ))}
                            </ul>
                        )}
                    </div>
                </>)}
            </Card>
        </div>
    );
}
