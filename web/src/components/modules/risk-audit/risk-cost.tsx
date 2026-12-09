'use client';

import { Card, CardBody, MetricTile, metricGridCls } from './risk-fields';
import { Button } from '@/components/ui/button';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

export function renderRiskCost(state: RiskAuditState) {
    const { t, costQuery, costRows, costTotals } = state;
    // 只有「请求成功且真的拿到了 rows 数组」才算有数据：请求中 / 报错 / 缺数据都显示「—」，不拿 0 冒充。
    const costReady = costQuery.isSuccess === true && Array.isArray(costQuery.data?.rows);
    return (<>
            {/* ⑥ 审查费用（GET /api/v1/request-audit/cost）：OpenAI 是精确零费用（真 0）；
                决策模型那一列没有可信估算就不填数字，展示「未估算」，不拿 0 冒充。
                读不出来就直说加载失败 + 重试，不把零值或空表当成结论。 */}
            {/* 卡片容器在调用点封口（共享 Card 在 risk-fields.tsx，不改）。 */}
            <div className="min-w-0 max-w-full overflow-hidden">
            <Card title={t('cost.title')} desc={t('cost.desc')} footer={<span className="min-w-0 max-w-full break-words">{t('cost.hint')}</span>}>
                {costQuery.isError ? (
                    <div role="alert" className="flex min-w-0 max-w-full flex-wrap items-center gap-2 px-4 py-4 text-sm text-destructive sm:px-6">
                        <span className="min-w-0 break-words">{t('cost.loadFailed')}</span>
                        <Button type="button" size="sm" variant="outline" className="ml-auto" disabled={costQuery.isFetching} onClick={() => void costQuery.refetch()}>{t('cost.retry')}</Button>
                    </div>
                ) : (<>
                <CardBody>
                    {/* 手机两列：数字可能很长（万级/亿级调用），格子 min-w-0 + 数字 truncate，
                        宁可省略号带 title，也不把格子/卡片撑宽。 */}
                    <div className={metricGridCls}>
                        {[
                            { label: t('cost.openaiCalls'), value: String(costTotals.openai), sub: t('cost.openaiCallsSub') },
                            { label: t('cost.decisionsCalls'), value: String(costTotals.decisions), sub: t('cost.decisionsCallsSub') },
                            { label: t('cost.cost'), value: t('cost.unestimated'), sub: t('cost.costSub') },
                            { label: t('cost.blocked'), value: String(costTotals.blocked), sub: t('cost.blockedSub') },
                        ].map((item) => (
                            <MetricTile
                                key={item.label}
                                label={item.label}
                                value={costReady ? item.value : '—'}
                                sub={item.sub}
                                title={costReady ? item.value : '—'}
                            />
                        ))}
                    </div>
                </CardBody>
                {/* 表格外层：横向滑自己的（w-full max-w-full overflow-x-auto），列一个不删、宽度不外泄。 */}
                <div className="relative w-full min-w-0 max-w-full overflow-x-auto">
                    <table className="w-full min-w-[36rem] text-sm">
                        <thead>
                            <tr className="border-y border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-6">{t('cost.colDate')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colOpenai')}</th>
                                <th className="w-[120px] px-2 py-2 text-right font-medium">{t('cost.colDecisions')}</th>
                                <th className="w-[100px] px-2 py-2 text-right font-medium">{t('cost.colLocal')}</th>
                                <th className="w-[110px] px-2 py-2 text-right font-medium">{t('cost.colIncomplete')}</th>
                                <th className="w-[100px] px-2 py-2 text-right font-medium">{t('cost.colBlocked')}</th>
                                <th className="w-[100px] py-2 pl-2 pr-4 text-right font-medium sm:pr-6">{t('cost.colCost')}</th>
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
                                <tr key={row.date} className="border-b border-border/50 last:border-b-0">
                                    <td className="py-2 pl-4 pr-2 text-xs tabular-nums sm:pl-6">{row.date}</td>
                                    <td className="px-2 py-2 text-right text-sm tabular-nums">{row.openai_calls}</td>
                                    <td className="px-2 py-2 text-right text-sm tabular-nums">{row.decisions_calls}</td>
                                    <td className="px-2 py-2 text-right text-sm tabular-nums">{row.local_runs}</td>
                                    <td className="px-2 py-2 text-right text-sm tabular-nums">{row.config_incomplete}</td>
                                    <td className="px-2 py-2 text-right text-sm tabular-nums">{row.blocked}</td>
                                    <td className="py-2 pl-2 pr-4 text-right text-sm text-muted-foreground sm:pr-6" title={t('cost.costZeroTip')}>{t('cost.unestimated')}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
                </>)}
            </Card>
            </div>
    </>);
}
