'use client';

import { Fragment, useMemo, useState } from 'react';
import { Check, ChevronLeft, ChevronRight, Copy, Loader2, ShieldCheck } from 'lucide-react';
import { Pill, btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { recordCallState, recordMethod } from './record-view';
import { formatRecordReason } from './record-reason';
import { extractReadableMessages, samplePreviewText } from './sample-viewer';
import type { RequestAuditRecord } from '@/api/endpoints/request-audit';
import { Card, formatRecordTime, formatRulesHit, formatScore } from './risk-fields';
import { RecordDetailSheet } from './record-detail-sheet';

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

/**
 * 原文查看器：可读原文 / 原始报文两档，复制的是**精确的 sample_text**（不 stringify、不重排）。
 *   - 可读原文由 sample-viewer 纯函数提取（每种角色每段文字原样，绝不 trim/mask/截断）；
 *   - 认不出结构就只给原始报文 + 一句说明；
 *   - 全部是 React 纯文本节点（无 dangerouslySetInnerHTML），不发请求、不写日志。
 */
function SampleViewer({ raw, t }: { raw: string; t: RiskAuditState['t'] }) {
    const extract = useMemo(() => extractReadableMessages(raw), [raw]);
    const [mode, setMode] = useState<'readable' | 'raw'>(extract.readable ? 'readable' : 'raw');
    const [copied, setCopied] = useState<'idle' | 'done' | 'failed'>('idle');
    const copy = async () => {
        try {
            await navigator.clipboard.writeText(raw);
            setCopied('done');
        } catch {
            setCopied('failed');
        }
    };
    return (
        <div className="min-w-0 max-w-full">
            {extract.readable ? (
                <div role="tablist" className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                    <button
                        type="button"
                        role="tab"
                        aria-selected={mode === 'readable'}
                        onClick={() => setMode('readable')}
                        className={cn(btn, 'h-8 text-xs max-sm:min-h-11', mode === 'readable' && 'bg-muted')}
                    >
                        {t('records.sampleReadable')}
                    </button>
                    <button
                        type="button"
                        role="tab"
                        aria-selected={mode === 'raw'}
                        onClick={() => setMode('raw')}
                        className={cn(btn, 'h-8 text-xs max-sm:min-h-11', mode === 'raw' && 'bg-muted')}
                    >
                        {t('records.sampleRaw')}
                    </button>
                </div>
            ) : null}
            <div className="mt-2 min-w-0 max-w-full">
                {mode === 'readable' && extract.readable ? (
                    <div className="flex min-w-0 max-w-full flex-col gap-2">
                        {extract.messages.map((message, index) => (
                            <div key={`${message.role}-${index}`} className="min-w-0 max-w-full">
                                {message.role ? <div className="text-[11px] font-medium leading-5 text-muted-foreground">{message.role}</div> : null}
                                <p className="min-w-0 max-w-full whitespace-pre-wrap break-words text-xs leading-5 text-foreground [overflow-wrap:anywhere]">{message.text}</p>
                            </div>
                        ))}
                    </div>
                ) : (
                    <pre data-slot="code-region" className="max-h-64 overflow-auto rounded-2xl bg-surface-code p-4 text-xs leading-5 whitespace-pre-wrap break-words text-foreground [overflow-wrap:anywhere]">{raw}</pre>
                )}
                {extract.readable ? null : (
                    <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('records.sampleUnparsed')}</p>
                )}
            </div>
            <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <button type="button" onClick={() => void copy()} className={cn(btn, 'h-8 text-xs max-sm:min-h-11')}>
                    {copied === 'done' ? <Check className="size-3.5 shrink-0" aria-hidden="true" /> : <Copy className="size-3.5 shrink-0" aria-hidden="true" />}
                    {copied === 'done' ? t('records.sampleCopied') : t('records.sampleCopy')}
                </button>
                {copied === 'failed' ? (
                    <span role="alert" className="min-w-0 break-words text-[11px] leading-5 text-destructive">{t('records.sampleCopyFailed')}</span>
                ) : null}
            </div>
        </div>
    );
}

/**
 * 展开区里的原始原因：白话那行只是翻译，原文必须能看（不脱敏、不截断、不重写）。
 * break-all 是因为上游错误串里带长 URL；换行不撑宽容器。
 */
function RawReason({ reason, t }: { reason: string; t: RiskAuditState['t'] }) {
    return (
        <div className="min-w-0 max-w-full">
            <div className="text-[11px] font-medium leading-5 text-muted-foreground">{t('records.reasonRaw')}</div>
            <p className="min-w-0 max-w-full break-all font-mono text-[11px] leading-5 text-muted-foreground">{reason}</p>
        </div>
    );
}

/** 加载 / 报错 / 空态的共用内容（桌面表格与手机卡片各渲染一份，口径一致）。 */
function RecordsState({ state, error, t }: {
    state: 'loading' | 'error' | 'empty';
    error?: string;
    t: RiskAuditState['t'];
}) {
    if (state === 'loading') return <Loader2 className="mx-auto size-5 animate-spin" />;
    if (state === 'error') return <span className="text-sm text-destructive">{t('records.loadFailed', { error: error ?? '' })}</span>;
    return (<>
        <ShieldCheck className="mx-auto size-6 text-muted-foreground/60" />
        <p className="mt-2 text-sm text-muted-foreground">{t('records.empty')}</p>
        <p className="mx-auto mt-1 max-w-xl text-xs leading-5 text-muted-foreground/80">{t('records.hint')}</p>
    </>);
}

/** 只标异常（selective-status-signal）：放行/已解除用低调文字，只有拦截、命中警告、未审等异常才给胶囊。 */
function VerdictMark({ tone, label }: { tone: ReturnType<RiskAuditState['recordVerdictTone']>; label: string }) {
    if (tone === 'ok') return <span className="text-xs text-muted-foreground">{label}</span>;
    return <Pill tone={tone}>{label}</Pill>;
}

export function renderRiskRecords(state: RiskAuditState) {
    const { t, recordsPage, setRecordsPage, expandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages, releasingBlockID, handleReleasePolicyBlock, toggleRecord, recordKeyLabel, recordOwnerLabel, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, retention } = state;
    const notice = recordsQuery.isLoading ? 'loading' as const : recordsQuery.isError ? 'error' as const : records.length === 0 ? 'empty' as const : null;
    const errorText = (recordsQuery.error as { message?: string } | null)?.message ?? '';
    const releaseButton = (record: RequestAuditRecord) => (
        record.policy_block_id && record.policy_event !== 'admin_release' ? (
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
                {releasingBlockID === record.policy_block_id ? <Loader2 className="size-3.5 animate-spin" /> : t('records.release')}
            </button>
        ) : (
            <span className="text-xs text-muted-foreground">—</span>
        )
    );
    const sampleButton = (record: RequestAuditRecord, expanded: boolean) => (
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
    );
    return (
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
                {/* 桌面（md+）：自己的横滚容器，列一个不删、宽度不外泄。 */}
                <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto md:block">
                    <table className="w-full min-w-[54rem] text-sm">
                        <thead>
                            <tr className="border-b border-hairline text-left text-xs text-muted-foreground">
                                <th className="w-[144px] py-2 pl-4 pr-2 font-medium sm:pl-6">{t('records.colTime')}</th>
                                <th className="w-[168px] px-2 py-2 font-medium">{t('records.colKey')}</th>
                                <th className="w-[104px] px-2 py-2 font-medium">{t('records.colMethod')}</th>
                                <th className="px-2 py-2 font-medium">{t('records.colRules')}</th>
                                <th className="w-[64px] px-2 py-2 text-right font-medium">{t('records.colScore')}</th>
                                <th className="w-[196px] px-2 py-2 font-medium">{t('records.colSample')}</th>
                                <th className="w-[88px] py-2 pl-2 pr-4 text-right font-medium sm:pr-6">{t('records.colAction')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {notice ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center text-muted-foreground sm:px-6">
                                        <RecordsState state={notice} error={errorText} t={t} />
                                    </td>
                                </tr>
                            ) : records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                const texts = recordTexts(t, record);
                                const owner = recordOwnerLabel(record);
                                return (
                                    <Fragment key={record.id}>
                                        <tr className="border-b border-hairline align-top last:border-b-0">
                                            <td className="py-4 pl-4 pr-2 whitespace-nowrap sm:pl-6">
                                                <div className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</div>
                                                <div className="mt-1 flex flex-wrap items-center gap-1">
                                                    <VerdictMark tone={recordVerdictTone(record)} label={recordVerdictLabel(record)} />
                                                    {record.policy_event ? <Pill tone="off">{recordPolicyEventLabel(record)}</Pill> : null}
                                                </div>
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-sm">{recordKeyLabel(record.api_key_id)}</div>
                                                <div className="truncate text-[11px] text-muted-foreground">#{record.api_key_id}</div>
                                                {owner ? <div className="truncate text-[11px] text-muted-foreground" title={t('records.owner', { name: owner })}>{t('records.owner', { name: owner })}</div> : null}
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-xs" title={texts.method}>{texts.method}</div>
                                                <div className="truncate text-[11px] text-muted-foreground" title={texts.call}>{texts.call}</div>
                                            </td>
                                            <td className="max-w-0 px-2 py-4">
                                                <div className="truncate text-xs" title={formatRulesHit(record.rules_hit)}>{formatRulesHit(record.rules_hit)}</div>
                                                {record.reason ? <div className="truncate text-[11px] text-muted-foreground" title={record.reason}>{formatRecordReason(record.reason, t)}</div> : null}
                                                {record.policy_block_id ? (
                                                    <div className="truncate text-[11px] text-muted-foreground" title={record.policy_block_id}>
                                                        {t('records.policyBlockID', { id: record.policy_block_id })}
                                                        {' · '}
                                                        {t('records.policyExpiresAt', { time: formatRecordTime(record.expires_at) })}
                                                    </div>
                                                ) : null}
                                            </td>
                                            <td className="px-2 py-4 text-right text-sm tabular-nums">{formatScore(record.max_score)}</td>
                                            <td className="max-w-0 px-2 py-4">
                                                {sample ? (<>
                                                    {/* 1–2 行未脱敏用户原话（CSS line-clamp 截显示，不截原文）。 */}
                                                    <p className="line-clamp-2 break-words text-xs leading-5 text-foreground" title={samplePreviewText(sample)}>{samplePreviewText(sample)}</p>
                                                    <div className="mt-1">{sampleButton(record, expanded)}</div>
                                                </>) : (
                                                    <span className="text-xs text-muted-foreground" title={t('records.noSampleTip')}>{t('records.noSample')}</span>
                                                )}
                                            </td>
                                            <td className="py-4 pl-2 pr-4 text-right sm:pr-6">{releaseButton(record)}</td>
                                        </tr>
                                        {expanded && sample ? (
                                            <tr className="border-b border-hairline last:border-b-0">
                                                <td colSpan={7} className="bg-surface-region px-4 py-4 sm:px-6">
                                                    <div className="min-w-0 max-w-full animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                                                        {record.reason ? <div className="mb-2"><RawReason reason={record.reason} t={t} /></div> : null}
                                                        <SampleViewer raw={sample} t={t} />
                                                    </div>
                                                </td>
                                            </tr>
                                        ) : null}
                                    </Fragment>
                                );
                            })}
                        </tbody>
                    </table>
                </div>

                {/* 手机（<md）：同一份数据的卡片；长文本换行、不撑宽页面。 */}
                <div className="md:hidden">
                    {notice ? (
                        <div className="px-4 py-8 text-center text-muted-foreground">
                            <RecordsState state={notice} error={errorText} t={t} />
                        </div>
                    ) : (
                        <ul className="divide-y divide-hairline">
                            {records.map((record) => {
                                const expanded = expandedRecords.has(record.id);
                                const sample = record.sample_text ?? '';
                                const texts = recordTexts(t, record);
                                const owner = recordOwnerLabel(record);
                                return (
                                    <li key={record.id} className="min-w-0 max-w-full px-4 py-4">
                                        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                                            <span className="text-xs tabular-nums text-muted-foreground">{formatRecordTime(record.created_at)}</span>
                                            <VerdictMark tone={recordVerdictTone(record)} label={recordVerdictLabel(record)} />
                                            {record.policy_event ? <Pill tone="off">{recordPolicyEventLabel(record)}</Pill> : null}
                                            <span className="ml-auto text-sm tabular-nums">{formatScore(record.max_score)}</span>
                                        </div>
                                        <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-baseline gap-2 text-xs">
                                            <span className="min-w-0 truncate font-medium">{recordKeyLabel(record.api_key_id)}</span>
                                            <span className="shrink-0 text-[11px] text-muted-foreground">#{record.api_key_id}</span>
                                            {owner ? <span className="min-w-0 truncate text-[11px] text-muted-foreground">{t('records.owner', { name: owner })}</span> : null}
                                        </div>
                                        <div className="mt-1 flex min-w-0 max-w-full flex-wrap items-baseline gap-2 text-[11px] leading-5 text-muted-foreground">
                                            <span className="min-w-0 truncate" title={texts.method}>{texts.method}</span>
                                            <span className="shrink-0">·</span>
                                            <span className="min-w-0 truncate" title={texts.call}>{texts.call}</span>
                                        </div>
                                        <div className="mt-1 min-w-0 max-w-full break-words text-xs leading-5">
                                            <span className="text-muted-foreground">{t('records.colRules')}：</span>
                                            {formatRulesHit(record.rules_hit)}
                                            {record.reason ? <span className="ml-1 text-[11px] text-muted-foreground" title={record.reason}>{formatRecordReason(record.reason, t)}</span> : null}
                                        </div>
                                        {record.policy_block_id ? (
                                            <div className="mt-1 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">
                                                {t('records.policyBlockID', { id: record.policy_block_id })}
                                                {' · '}
                                                {t('records.policyExpiresAt', { time: formatRecordTime(record.expires_at) })}
                                            </div>
                                        ) : null}
                                        {sample ? (
                                            <p className="mt-2 line-clamp-2 break-words text-xs leading-5 text-foreground" title={samplePreviewText(sample)}>{samplePreviewText(sample)}</p>
                                        ) : null}
                                        <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                                            {sample ? (
                                                <RecordDetailSheet
                                                    expanded={expanded}
                                                    onToggle={() => toggleRecord(record.id)}
                                                    expandLabel={t('records.expand')}
                                                    collapseLabel={t('records.collapse')}
                                                    title={recordVerdictLabel(record)}
                                                    description={formatRecordTime(record.created_at)}
                                                >
                                                    {record.reason ? <RawReason reason={record.reason} t={t} /> : null}
                                                    <SampleViewer raw={sample} t={t} />
                                                </RecordDetailSheet>
                                            ) : <span className="text-xs text-muted-foreground" title={t('records.noSampleTip')}>{t('records.noSample')}</span>}
                                            {releaseButton(record)}
                                        </div>
                                        {expanded && sample ? (
                                            <div className="mt-2 flex flex-col gap-2 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                                                {record.reason ? <RawReason reason={record.reason} t={t} /> : null}
                                                <SampleViewer raw={sample} t={t} />
                                            </div>
                                        ) : null}
                                    </li>
                                );
                            })}
                        </ul>
                    )}
                </div>
            </Card>
        </div>
    );
}
