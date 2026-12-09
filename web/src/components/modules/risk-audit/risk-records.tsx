'use client';

import { Fragment } from 'react';
import { ChevronLeft, ChevronRight, Loader2, ShieldCheck } from 'lucide-react';
import { Pill, btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { recordCallState, recordMethod } from './record-view';
import type { RequestAuditRecord } from '@/api/endpoints/request-audit';
import { Card, formatRecordTime, formatRulesHit, formatScore } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

/**
 * 方法 / 调用状态的展示文案：
 *   - policy 事件是事件行（不是审查调用），两栏都给「—」；
 *   - 未知非空 method 显示原值（绝不默认成 decisions，否则会把不相干的方法读成缓存命中）；
 *   - 只有 method 缺省的旧行才按 decisions 说话。
 */
function recordTexts(t: RiskAuditState['t'], record: RequestAuditRecord): { method: string; call: string } {
    const method = recordMethod(record);
    if (!method) return { method: '—', call: '—' };
    const raw = (record.method ?? '').trim();
    const methodText = method === 'local'
        ? t('records.methodLocal')
        : method === 'openai'
            ? t('records.methodOpenAI')
            : method === 'decisions'
                ? t('records.methodDecisions')
                : (raw || '—');
    const call = recordCallState(record);
    const callText = call === 'upstream'
        ? t('records.calledUpstream')
        : call === 'cache' ? t('records.calledCache') : t('records.calledNone');
    return { method: methodText, call: callText };
}

export function renderRiskRecords(state: RiskAuditState) {
    const { t, error, isLoading, recordsPage, setRecordsPage, expandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages, releasingBlockID, handleReleasePolicyBlock, toggleRecord, recordKeyLabel, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, retention } = state;
    return (<>
            {/* ⑤ 拦截记录：GET /api/v1/request-audit/records（next-1129 第 5 件补完） */}
            {/* 卡片容器在调用点封口（共享 Card 在 risk-fields.tsx，不改）：
                min-w-0 max-w-full overflow-hidden —— 宽表格只能在自己的滚动区里宽，撑不宽卡片。 */}
            <div className="min-w-0 max-w-full overflow-hidden">
            <Card
                title={t('records.title')}
                desc={t('records.desc')}
                footer={(
                    <>
                        <span className="min-w-0 max-w-full break-words">{t('records.total', { n: recordsTotal })}</span>
                        {/* 保留期只读提示：设置在 request_audit JSON 里（页面不改），缺省按后端默认 30/180 天。 */}
                        <span className="min-w-0 max-w-full break-words text-muted-foreground/80">{t('records.retention', { text: retention.text, row: retention.row })}</span>
                        {/* 翻页：390px 下独占整行并按需换行（不再用 ml-auto 硬顶一排），页脚不会被撑宽、也不会跑出卡片。 */}
                        {recordsTotalPages > 1 ? (
                            <span className="flex w-full min-w-0 max-w-full flex-wrap items-center gap-2 sm:ml-auto sm:w-auto">
                                <button
                                    type="button"
                                    data-compact="true"
                                    className={cn(btn, 'h-8 min-w-0 max-w-full max-sm:min-h-11')}
                                    disabled={recordsPage <= 1 || recordsQuery.isFetching}
                                    onClick={() => setRecordsPage((value) => Math.max(1, value - 1))}
                                    aria-label={t('records.prev')}
                                >
                                    <ChevronLeft className="size-4 shrink-0" />
                                    {t('records.prev')}
                                </button>
                                <span className="shrink-0 tabular-nums">{t('records.pageOf', { current: recordsPage, total: recordsTotalPages })}</span>
                                <button
                                    type="button"
                                    data-compact="true"
                                    className={cn(btn, 'h-8 min-w-0 max-w-full max-sm:min-h-11')}
                                    disabled={recordsPage >= recordsTotalPages || recordsQuery.isFetching}
                                    onClick={() => setRecordsPage((value) => Math.min(recordsTotalPages, value + 1))}
                                    aria-label={t('records.next')}
                                >
                                    {t('records.next')}
                            <ChevronRight className="size-4 shrink-0" />
                                </button>
                            </span>
                        ) : null}
                    </>
                )}
            >
                {/* 表格外层：横向滑自己的（w-full max-w-full overflow-x-auto），列一个不删、宽度不外泄。 */}
                <div className="relative w-full min-w-0 max-w-full overflow-x-auto">
                    <table className="w-full min-w-[48rem] text-sm">
                        <thead>
                            <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                                <th className="w-[152px] py-2 pl-4 pr-2 font-medium sm:pl-6">{t('records.colTime')}</th>
                                <th className="w-[168px] px-2 py-2 font-medium">{t('records.colKey')}</th>
                                <th className="w-[104px] px-2 py-2 font-medium">{t('records.colMethod')}</th>
                                <th className="px-2 py-2 font-medium">{t('records.colRules')}</th>
                                <th className="w-[72px] px-2 py-2 text-right font-medium">{t('records.colScore')}</th>
                                <th className="w-[88px] py-2 pl-2 pr-2 text-right font-medium">{t('records.colSample')}</th>
                                <th className="w-[96px] py-2 pl-2 pr-4 text-right font-medium sm:pr-6">{t('records.colAction')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {recordsQuery.isLoading ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center text-muted-foreground sm:px-6">
                                        <Loader2 className="mx-auto size-5 animate-spin" />
                                    </td>
                                </tr>
                            ) : recordsQuery.isError ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center text-sm text-destructive sm:px-6">
                                        {t('records.loadFailed', { error: (recordsQuery.error as { message?: string } | null)?.message ?? '' })}
                                    </td>
                                </tr>
                            ) : records.length === 0 ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center sm:px-6">
                                        <ShieldCheck className="mx-auto size-6 text-muted-foreground/60" />
                                        <p className="mt-2 text-sm text-muted-foreground">{t('records.empty')}</p>
                                        <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
                                    </td>
                                </tr>
                            ) : records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                const texts = recordTexts(t, record);
                                return (
                                    <Fragment key={record.id}>
                                        <tr className="border-b border-border/50 align-top last:border-b-0">
                                            <td className="py-4 pl-4 pr-2 whitespace-nowrap sm:pl-6">
                                                <div className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</div>
                                                <div className="mt-1 flex flex-wrap items-center gap-1">
                                                    <Pill tone={recordVerdictTone(record)}>{recordVerdictLabel(record)}</Pill>
                                                    {record.policy_event ? <Pill tone="off">{recordPolicyEventLabel(record)}</Pill> : null}
                                                </div>
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-sm">{recordKeyLabel(record.api_key_id)}</div>
                                                <div className="truncate text-[11px] text-muted-foreground">#{record.api_key_id}</div>
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-xs" title={texts.method}>{texts.method}</div>
                                                <div className="truncate text-[11px] text-muted-foreground" title={texts.call}>{texts.call}</div>
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-xs" title={formatRulesHit(record.rules_hit)}>{formatRulesHit(record.rules_hit)}</div>
                                                {record.reason ? <div className="truncate text-[11px] text-muted-foreground" title={record.reason}>{record.reason}</div> : null}
                                                {record.policy_block_id ? (
                                                    <div className="truncate text-[11px] text-muted-foreground" title={record.policy_block_id}>
                                                        {t('records.policyBlockID', { id: record.policy_block_id })}
                                                        {' · '}
                                                        {t('records.policyExpiresAt', { time: formatRecordTime(record.expires_at) })}
                                                    </div>
                                                ) : null}
                                            </td>
                                            <td className="px-2 py-4 text-right text-sm tabular-nums">{formatScore(record.max_score)}</td>
                                            <td className="py-4 pl-2 pr-4 text-right sm:pr-6">
                                                {sample ? (
                                                    <button
                                                        type="button"
                                                        data-compact="true"
                                                        className={cn(btn, 'h-7 px-2 text-xs max-sm:min-h-11')}
                                                        aria-expanded={expanded}
                                                        aria-label={expanded ? t('records.collapse') : t('records.expand')}
                                                        onClick={() => toggleRecord(record.id)}
                                                    >
                                                        {expanded ? t('records.collapse') : t('records.expand')}
                                                    </button>
                                                ) : (
                                                    <span className="text-xs text-muted-foreground" title={t('records.noSampleTip')}>{t('records.noSample')}</span>
                                                )}
                                            </td>
                                            <td className="py-4 pl-2 pr-4 text-right sm:pr-6">
                                                {record.policy_block_id && record.policy_event !== 'admin_release' ? (
                                                    <button
                                                        type="button"
                                                        data-compact="true"
                                                        className={cn(btn, 'h-7 px-2 text-xs max-sm:min-h-11')}
                                                        disabled={releasingBlockID === record.policy_block_id}
                                                        aria-label={t('records.release')}
                                                        onClick={() => {
                                                            if (record.policy_block_id) handleReleasePolicyBlock(record.policy_block_id);
                                                        }}
                                                    >
                                                        {releasingBlockID === record.policy_block_id ? (
                                                            <Loader2 className="size-3.5 animate-spin" />
                                                        ) : (
                                                            t('records.release')
                                                        )}
                                                    </button>
                                                ) : (
                                                    <span className="text-xs text-muted-foreground">—</span>
                                                )}
                                            </td>
                                        </tr>
                                        {expanded && sample ? (
                                            <tr className="border-b border-border/50 last:border-b-0">
                                                <td colSpan={7} className="bg-muted/20 px-4 py-4 sm:px-6">
                                                    <pre className="max-h-64 overflow-auto rounded-lg border border-border/60 bg-background p-4 text-xs leading-5 whitespace-pre-wrap break-words text-foreground [overflow-wrap:anywhere]">{sample}</pre>
                                                </td>
                                            </tr>
                                        ) : null}
                                    </Fragment>
                                );
                            })}
                        </tbody>
                    </table>
                </div>
            </Card>
            </div>
    </>);
}
