'use client';

import { Fragment, useMemo, useState } from 'react';

import { AuditReview } from './audit-review';
import { ReviewRules, ThresholdTrial } from './audit-review-rules';
import { Check, ChevronLeft, ChevronRight, Copy, Loader2, ShieldCheck } from 'lucide-react';
import { Pill, btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { Switch } from '@/components/ui/switch';
import { recordCallState, recordCostLabel, recordHitInfo, recordMethod } from './record-view';
import { normalizePresetLocale } from './rule-presets';
import { formatRecordReason } from './record-reason';
import { extractReadableMessages, samplePreviewText } from './sample-viewer';
import type { RequestAuditRecord } from '@/api/endpoints/request-audit';
import { Card, formatRecordTime, formatScore } from './risk-fields';
import { BottomSheet } from '../../ui/bottom-sheet';
import { RecordDetailSheet } from './record-detail-sheet';

import type { useRiskAuditPage } from './use-risk-audit-page';

const METHODS = ['', 'decisions', 'openai', 'reply_local', 'local', 'policy'] as const;
type Method = typeof METHODS[number];
type Filters = {
    recordMethodFilter?: Method;
    setRecordMethodFilter?: (method: Method) => void;
    recordVerdictFilter?: '' | 'abnormal';
    setRecordVerdictFilter?: (verdict: '' | 'abnormal') => void;
};
type RiskAuditState = Omit<ReturnType<typeof useRiskAuditPage>, keyof Filters> & Filters;

const COPY = {
    zh_hans: {
        '': '全部', decisions: '决策模型', openai: 'OpenAI 审查', reply_local: '边生成边拦截', local: '本地词条', policy: '上游拒答',
        abnormal: '仅看异常', cost: '单次花费', verdict: '结论', details: '命中与原因', view: '查看原文', actions: '操作', review: '复核',
    },
    zh_hant: {
        '': '全部', decisions: '決策模型', openai: 'OpenAI 審查', reply_local: '邊生成邊攔截', local: '本機詞條', policy: '上游拒答',
        abnormal: '僅看異常', cost: '單次花費', verdict: '結論', details: '命中與原因', view: '查看原文', actions: '操作', review: '複核',
    },
    en: {
        '': 'All', decisions: 'Decision model', openai: 'OpenAI moderation', reply_local: 'Live output blocking', local: 'Local terms', policy: 'Upstream refusal',
        abnormal: 'Issues only', cost: 'Cost', verdict: 'Verdict', details: 'Matches & reasons', view: 'View original', actions: 'Actions', review: 'Review',
    },
};

function recordTime(iso?: string) {
    if (!iso || !Number.isFinite(Date.parse(iso))) return '';
    return formatRecordTime(iso);
}

function compactTime(iso: string) {
    const date = new Date(iso);
    const two = (n: number) => String(n).padStart(2, '0');
    return two(date.getMonth() + 1) + '/' + two(date.getDate()) + ' ' + two(date.getHours()) + ':' + two(date.getMinutes()) + ':' + two(date.getSeconds());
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
    </>);
}

/** 只标异常（selective-status-signal）：放行/已解除用低调文字，只有拦截、命中警告、未审等异常才给胶囊。 */
function VerdictMark({ tone, label }: { tone: ReturnType<RiskAuditState['recordVerdictTone']>; label: string }) {
    if (tone === 'ok') return <span className="text-xs text-muted-foreground">{label}</span>;
    return <Pill tone={tone} className="whitespace-normal text-center [overflow-wrap:anywhere]">{label}</Pill>;
}

// 只折叠当前页中有真实日志 ID 的阶段；老记录各自独立。负号区分组开关与原文抽屉。
export function groupAuditRecords(records: RequestAuditRecord[], expanded: ReadonlySet<number>) {
    const groups = new Map<number, RequestAuditRecord[]>();
    for (const record of records) {
        const key = record.relay_log_id ? -record.relay_log_id : record.id;
        const group = groups.get(key);
        if (group) group.push(record);
        else groups.set(key, [record]);
    }
    return Array.from(groups).flatMap(([key, group]) => {
        const open = key < 0 && expanded.has(key);
        const head = group.find((r) => r.verdict === 'block') ?? group.find((r) => r.verdict === 'observe') ?? group[0];
        const visible = open ? [head, ...group.filter((r) => r !== head)] : [head];
        return visible.map((record, index) => ({ record, key, open, count: index ? 0 : group.length }));
    });
}

export function renderRiskRecords(state: RiskAuditState) {
    const scope = [state.recordsPage, state.recordLogID, state.recordMethodFilter, state.recordVerdictFilter].join(':');
    return <RiskRecords key={scope} state={state} />;
}

function RiskRecords({ state }: { state: RiskAuditState }) {
    const [reviewId, setReviewId] = useState<number | null>(null);

    const { t, recordsPage, setRecordsPage, expandedRecords, recordsQuery, records, recordsTotal, recordsTotalPages, releasingBlockID, handleReleasePolicyBlock, toggleRecord, recordKeyLabel, recordOwnerLabel, recordVerdictTone, recordVerdictLabel, recordPolicyEventLabel, retention } = state;
    const notice = recordsQuery.isLoading ? 'loading' as const : recordsQuery.isError ? 'error' as const : records.length === 0 ? 'empty' as const : null;
    const errorText = (recordsQuery.error as { message?: string } | null)?.message ?? '';
    const copy = COPY[normalizePresetLocale(state.locale)];
    const methodFilter = state.recordMethodFilter ?? '';
    const abnormal = state.recordVerdictFilter === 'abnormal';
    const released = new Set(records.filter((r) => r.policy_event === 'admin_release').map((r) => r.policy_block_id));
    const rows = groupAuditRecords(records, expandedRecords).map(({ record, key: groupKey, open, count }) => {
        const canReview = Number.isSafeInteger(record.id) && record.id > 0;
        const selected = canReview && reviewId === record.id;
        const method = recordMethod(record);
        const label = method === 'unknown' ? record.method : copy[method ?? 'policy'];
        const preview = record.sample_text ? samplePreviewText(record.sample_text) : '';
        const review = selected ? (
            <AuditReview key={record.id} recordId={record.id} verdict={recordVerdictLabel(record)} locale={state.locale}
                sample={preview} stage={[label, record.duration_ms > 0 && (record.duration_ms + ' ms')].filter(Boolean).join(' · ')}
                onClose={() => setReviewId(null)}>
                {record.sample_text && record.sample_text !== preview && <details>
                    <summary className="min-h-11 cursor-pointer py-3 text-sm text-primary">{copy.view}</summary>
                    <SampleViewer raw={record.sample_text} t={t} />
                </details>}
                {record.reason && <RawReason reason={record.reason} t={t} />}
                <ReviewRules record={record} locale={state.locale} rules={state.config.rules} disabled={state.setSetting.isPending || !!state.editing}
                    onEdit={(rule) => { setReviewId(null); state.setEditing({ mode: 'edit', rule }); }} />
            </AuditReview>
        ) : null;
        const links = (
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 text-xs text-primary">
                {canReview && <button type="button" className="min-h-8 max-md:min-h-11 max-md:min-w-11" aria-expanded={selected}
                    aria-label={`${copy.review} #${record.id}`} onClick={() => setReviewId(selected ? null : record.id)}>{copy.review}</button>}
                {count > 1 && <button type="button" aria-expanded={open} className="max-md:min-h-11" onClick={() => toggleRecord(groupKey)}>
                    {open ? t('records.collapse') : t('records.stages', { n: count })}
                </button>}
                {!!count && !!record.relay_log_id && <button type="button" className="max-md:min-h-11" onClick={() => state.setDetailLogID(record.relay_log_id)}>
                    {t('records.openLog')}
                </button>}
            </div>
        );
        const cached = recordCallState(record) === 'cache';
        const cost = recordCostLabel(record, state.locale);
        const model = record.audit_model?.trim();
        const duration = [
            record.duration_ms > 0 && record.duration_ms + 'ms',
            record.called && record.dispatch_count != null && t('cost.runs', { count: record.dispatch_count }),
            record.called && record.usage_state && record.usage_state !== 'missing' && record.usage_state !== 'none'
                && (record.input_tokens + ' / ' + (record.output_tokens ?? 0) + ' Token'),
        ].filter(Boolean).join(' · ');
        const time = recordTime(record.created_at);
        const key = record.api_key_id > 0 ? recordKeyLabel(record.api_key_id) : '';
        const owner = recordOwnerLabel(record);
        const identity = [
            record.api_key_id > 0 ? 'Key #' + record.api_key_id : '',
            owner ? t('records.owner', { name: owner }) : '',
            key && key !== '#' + String(record.api_key_id).slice(-4) ? key : '',
        ].filter(Boolean).join(' · ');
        const hit = recordHitInfo(record);
        const score = (record.max_score ?? 0) > 0 ? formatScore(record.max_score) : null;
        const blockID = record.policy_block_id ?? '';
        const expiry = recordTime(record.expires_at);
        const canRelease = blockID && !released.has(blockID) && record.verdict !== 'released'
            && (!record.expires_at || Date.parse(record.expires_at) > (recordsQuery.dataUpdatedAt ?? 0));
        const sample = record.sample_text ?? '';
        const expanded = expandedRecords.has(record.id);
        return {
            record, links, review, time, model, duration, cost, cached, identity, sample, expanded, preview,
            engine: (
                <span className={cn(
                    'inline-flex min-w-0 max-w-full items-center gap-1 rounded-full px-2 py-1 text-[11px] font-medium leading-4 [overflow-wrap:anywhere]',
                    method === 'decisions' || method === 'reply_local' ? 'bg-primary/10 text-foreground' : 'bg-muted text-foreground',
                )}>
                    <i aria-hidden="true" className={cn('size-1.5 shrink-0 rounded-full', method === 'decisions' || method === 'openai' ? 'bg-primary' : 'bg-muted-foreground')} />
                    {label}
                </span>
            ),
            verdict: <VerdictMark tone={recordVerdictTone(record)} label={recordVerdictLabel(record)} />,
            details: hit || score || record.reason?.trim() || blockID ? (
                <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs leading-5 [overflow-wrap:anywhere]">
                    {hit ? <span className="min-w-0">{hit}</span> : null}
                    {score ? <span className="tabular-nums text-muted-foreground">{t('records.colScore')} {score}</span> : null}
                    {record.reason?.trim() ? <span className="min-w-0 text-muted-foreground" title={record.reason}>{formatRecordReason(record.reason, t)}</span> : null}
                    {blockID ? (
                        <span className="min-w-0 text-muted-foreground">
                            {[recordPolicyEventLabel(record), t('records.policyBlockID', { id: blockID }),
                                expiry && t('records.policyExpiresAt', { time: expiry })].filter(Boolean).join(' · ')}
                        </span>
                    ) : null}
                </div>
            ) : null,
            release: canRelease ? (
                <button
                    type="button"
                    className={cn(btn, 'h-auto min-h-7 max-w-full whitespace-normal px-2 text-xs max-md:min-h-11')}
                    disabled={releasingBlockID === blockID}
                    aria-label={t('records.release')}
                    onClick={() => handleReleasePolicyBlock(blockID)}
                >
                    {releasingBlockID === blockID ? <Loader2 className="size-3.5 animate-spin" /> : t('records.release')}
                </button>
            ) : null,
            viewer: sample ? (
                <div className="flex min-w-0 flex-col gap-2 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                    {record.reason ? <RawReason reason={record.reason} t={t} /> : null}
                    <SampleViewer raw={sample} t={t} />
                </div>
            ) : null,
        };
    });
    const active = rows.find(({ expanded, sample }) => expanded && sample);
    if (reviewId !== null && (notice || active || state.detailLogID || state.editing || !rows.some((row) => row.review))) {
        setReviewId(null);
    }
    return (
        <div className="min-w-0 max-w-full overflow-hidden [&_table]:table-fixed">
            <Card
                title={t('records.title')}
                actions={(
                    <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
                    <button type="button" className={cn(btn, 'h-8 text-xs max-md:min-h-11')} onClick={state.clearCache} disabled={state.clearing}>
                        {t('records.clearCache')}
                    </button>
                    <label className="ml-auto flex min-w-0 items-center gap-2 text-xs">
                        {copy.abnormal}
                        <Switch
                            checked={abnormal}
                            disabled={!state.setRecordVerdictFilter}
                            aria-label={copy.abnormal}
                            onCheckedChange={(on) => state.setRecordVerdictFilter?.(on ? 'abnormal' : '')}
                        />
                    </label>
                    </div>
                )}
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
                <div role="group" aria-label={t('records.colMethod')} className="flex min-w-0 flex-wrap items-center gap-1 px-4 pb-2 sm:px-6">
                    {state.recordLogID ? <button type="button" className={cn(btn, 'text-xs max-md:min-h-11')}
                        onClick={() => { state.setRecordLogID(undefined); setRecordsPage(1); }}>
                        {t('records.clearLog', { id: state.recordLogID })} ×
                    </button> : null}
                    {METHODS.map((method) => (
                        <button
                            key={method}
                            type="button"
                            aria-pressed={methodFilter === method}
                            disabled={!state.setRecordMethodFilter}
                            onClick={() => state.setRecordMethodFilter?.(method)}
                            className="min-h-8 max-w-full rounded-full px-2 text-xs text-muted-foreground transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring aria-pressed:bg-primary/15 aria-pressed:font-medium aria-pressed:text-foreground max-md:min-h-11"
                        >
                            {copy[method]}
                        </button>
                    ))}
                </div>
                <div className="px-4 sm:px-6">
                    {rows.find((row) => row.review)?.review ?? <ThresholdTrial locale={state.locale} />}
                </div>
                <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto md:block">
                    <table className="w-full min-w-[36rem] text-sm">
                        <thead>
                            <tr className="border-b border-hairline text-left text-xs text-muted-foreground [overflow-wrap:anywhere]">
                                <th className="w-[15%] py-2 pl-6 pr-2 font-medium">{t('records.colTime')}</th>
                                <th className="w-[14%] px-2 py-2 font-medium">{t('records.colKey')}</th>
                                <th className="w-[19%] px-2 py-2 font-medium">{t('records.colMethod')}</th>
                                <th className="w-[12%] px-2 py-2 font-medium">{copy.verdict}</th>
                                <th className="w-[11%] px-2 py-2 text-right font-medium">{copy.cost}</th>
                                <th className="px-2 py-2 font-medium">{copy.details}</th>
                                <th className="w-[14%] py-2 pl-2 pr-6 text-right font-medium">{copy.actions}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {notice ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center text-muted-foreground sm:px-6">
                                        <RecordsState state={notice} error={errorText} t={t} />
                                    </td>
                                </tr>
                            ) : rows.map(({ record, links, time, identity, engine, model, duration, cached, verdict, cost, details, sample, preview, expanded, release }) => (
                                <Fragment key={record.id}>
                                    <tr className="align-top text-xs leading-5 hover:bg-muted/30 [overflow-wrap:anywhere]">
                                        <td className="py-4 pl-6 pr-2 tabular-nums text-muted-foreground">{time}{links}</td>
                                        <td className="px-2 py-4">{identity}</td>
                                        <td className="px-2 py-4">
                                            {engine}
                                            {cached && <span className="ml-1 rounded-md bg-muted px-1 text-[11px]">{t('records.calledCache')}</span>}
                                            {model ? <div className="mt-1 [overflow-wrap:anywhere]" title={model}>{model}</div> : null}
                                            {duration ? <div className="text-[11px] tabular-nums text-muted-foreground">{duration}</div> : null}
                                        </td>
                                        <td className="px-2 py-4">{verdict}</td>
                                        <td className="px-2 py-4 text-right tabular-nums [overflow-wrap:anywhere]">{cost}</td>
                                        <td className="px-2 py-4">
                                            {details}
                                            {sample ? <p className="line-clamp-2 text-muted-foreground">{preview}</p> : null}
                                        </td>
                                        <td className="py-4 pl-2 pr-6">
                                            {sample || release ? (
                                                <div className="flex min-w-0 flex-wrap justify-end gap-2">
                                                    {sample ? (
                                                        <button
                                                            type="button"
                                                            aria-expanded={expanded}
                                                            onClick={() => toggleRecord(record.id)}
                                                            className="max-w-full text-right text-xs font-medium text-foreground hover:underline"
                                                        >
                                                            {expanded ? t('records.collapse') : copy.view}
                                                        </button>
                                                    ) : null}
                                                    {release}
                                                </div>
                                            ) : null}
                                        </td>
                                    </tr>

                                </Fragment>
                            ))}
                        </tbody>
                    </table>
                </div>
                <div className="md:hidden">
                    {notice ? (
                        <div className="px-4 py-8 text-center text-muted-foreground">
                            <RecordsState state={notice} error={errorText} t={t} />
                        </div>
                    ) : (
                        <ul className="min-w-0 px-4 pb-4">
                            {rows.map(({ record, links, time, identity, engine, model, duration, cached, verdict, cost, details, sample, preview, expanded, viewer, release }) => (
                                <li key={record.id} className="min-w-0 space-y-2 py-2">
                                    <div className="flex min-w-0 items-start justify-between gap-2">
                                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                                            {engine}
                                            {model ? <span className="min-w-0 max-w-full [overflow-wrap:anywhere]" title={model}>{model}</span> : null}
                                            {duration ? <span className="tabular-nums text-muted-foreground">{duration}</span> : null}
                                        </div>
                                        <div className="flex max-w-[42%] flex-wrap items-center justify-end gap-x-2 gap-y-1 text-xs">
                                            {verdict}
                                            {cost ? <span className="tabular-nums [overflow-wrap:anywhere]">{cached ? '$0' : cost}</span> : null}
                                        </div>
                                    </div>
                                    {identity || cached || time ? (
                                        <div className="flex min-w-0 items-center gap-2 text-[11px] leading-4 text-muted-foreground">
                                            {identity ? <span className="min-w-0 truncate" title={identity}>{identity}</span> : null}
                                            {cached ? <span className="shrink-0">{t('records.calledCache')}</span> : null}
                                            {time ? <time dateTime={record.created_at} title={time} className="ml-auto shrink-0 tabular-nums">{compactTime(record.created_at)}</time> : null}
                                        </div>
                                    ) : null}
                                    {details}
                                    {sample && <p className="line-clamp-2 break-words text-xs text-muted-foreground">{preview}</p>}
                                    {links}

                                    {sample || release ? (
                                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                                            {sample ? (
                                                <RecordDetailSheet
                                                    expanded={expanded}
                                                    onToggle={() => toggleRecord(record.id)}
                                                    expandLabel={copy.view}
                                                    collapseLabel={t('records.collapse')}
                                                    title={recordVerdictLabel(record)}
                                                    description={time}
                                                >
                                                    {viewer}
                                                </RecordDetailSheet>
                                            ) : null}
                                            {release}
                                        </div>
                                    ) : null}
                                </li>
                            ))}
                        </ul>
                    )}
                </div>
            </Card>
            {active && <BottomSheet open onOpenChange={(open) => { if (!open) toggleRecord(active.record.id); }}
                title={recordVerdictLabel(active.record)} description={active.time}>{active.viewer}</BottomSheet>}
        </div>
    );
}
