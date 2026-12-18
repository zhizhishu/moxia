'use client';

import { AlertTriangle, Binary, ChevronRight, Loader2, XCircle,
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { TONE_DOT_CLASS } from '@/lib/audit-highlights';
import { probeReasonLabel } from './v6';
import { DriftReportCard } from './DriftReportCard';
import { BaselineComparisonCard } from './BaselineComparisonCard';

import { formatDuration, type PageState } from './page-model';

import type { useAuditPageState } from './use-audit-page-state';
import type { useAuditReportView } from './use-audit-report-view';
type ViewState = ReturnType<typeof useAuditPageState> & ReturnType<typeof useAuditReportView>;
import type { useAuditPageActions } from './use-audit-page-actions';
export type AuditPageContext = ViewState & ReturnType<typeof useAuditPageActions>;

import { FingerprintCard } from './FingerprintCard';
import { ProvenanceCard } from './ProvenanceCard';
export function renderAuditReport(state: AuditPageContext) {
    const { t, enqueueAudit, pageState, report, errorText, setOpenRow, setRecompare, hlwyCatalog, recompareHlwy, saveHlwyBaseline, auditView, rows, fingerprint, highlights, provenance, warnCount, insufficientCount, recompareView, activeView, hasStoredHeadline, copy, rerunHlwy, saveHlwyResult, recompareWith, exportHlwyFull, exportHlwyLegacy, hlwySaveCheck, retestFingerprint, exportJson } = state;
    if (pageState === 'report' && state.storedDrift) {
        return <DriftReportCard key={state.storedDrift.id} resultId={state.storedDrift.id} report={state.storedDrift.report} />;
    }
    return (
                <section className="min-w-0 max-w-full overflow-x-clip rounded-3xl border border-border bg-card p-4 sm:p-5">
                    {pageState === 'running' && (
                        <div className="flex min-h-80 flex-col items-center justify-center text-center">
                            <Loader2 className="mb-3 size-8 animate-spin text-primary" />
                            <h3 className="text-lg font-semibold">正在检查</h3>
                        </div>
                    )}

                    {pageState === 'error' && (
                        <div className="flex min-h-80 flex-col items-center justify-center text-center">
                            <AlertTriangle className="mb-3 size-8 text-amber-600" />
                            <h3 className="text-lg font-semibold">执行未完成</h3>
                            <p className="mt-1 max-w-md break-words text-sm text-muted-foreground">{errorText || '这次没有拿到完整报告。网络或额度问题不记为造假。'}</p>
                        </div>
                    )}

                    {pageState === 'cancelled' && (
                        <div className="flex min-h-80 flex-col items-center justify-center text-center">
                            <XCircle className="mb-3 size-8 text-muted-foreground" />
                            <h3 className="text-lg font-semibold">{t('cancelledTitle')}</h3>
                            <p className="mt-1 max-w-md text-sm text-muted-foreground">{t('cancelledBody')}</p>
                        </div>
                    )}
                    {pageState === 'report' && report && copy && (
                        <div className="min-w-0 space-y-4 sm:space-y-5">
                            <div className="flex flex-wrap items-start justify-between gap-3">
                                <p className="min-w-0 text-xs text-muted-foreground">本次报告 {report.finished_at ? new Date(report.finished_at).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false }) : '—'}</p>
                                {/* hlwy 报告的导出在卡片内部（一份完整、一份旧格式），
                                    这里不再放一个“整份 spread 出去”的按钮。 */}
                                {!activeView && (
                                    <Button type="button" variant="outline" size="sm" className="rounded-full" onClick={exportJson}>导出 JSON</Button>
                                )}
                            </div>
                            <div className="min-w-0">
                                <h3 className="flex min-w-0 items-start gap-2 text-xl font-semibold tracking-tight [overflow-wrap:anywhere] sm:text-2xl">
                                    {activeView
                                        ? <Binary className="mt-1 size-5 shrink-0 text-muted-foreground" />
                                        : <AlertTriangle className={cn('mt-1 size-5 shrink-0', warnCount > 0 ? 'text-amber-600' : 'text-muted-foreground')} />}
                                    <span className="min-w-0 break-all">{copy.title}</span>
                                </h3>
                                <p className="mt-1 min-w-0 text-sm text-muted-foreground [overflow-wrap:anywhere]">{copy.sub}</p>
                                {/* 存下来的 headline 原样展示（不重写、不改档）；但只要有证据不足的行，
                                    就另起一句中性提示——旧标题可能是一份「未见异常」的老结论，
                                    底下的行却什么都没查清，两者必须同屏说清楚。 */}
                                {hasStoredHeadline && insufficientCount > 0 && (
                                    <p className="mt-1 text-xs leading-5 text-muted-foreground">
                                        {t('headlineInsufficientSub', { count: insufficientCount })}
                                    </p>
                                )}
                                {/* 要点行：后端给几条短句就列几条；没有就整块不渲染。 */}
                                {highlights.length > 0 && (
                                    <ul className="mt-2 grid gap-1">
                                        {highlights.map((row) => (
                                            <li key={row.key} className="flex items-start gap-1.5 text-xs leading-5">
                                                <span className={cn('mt-1.5 size-1.5 shrink-0 rounded-full', TONE_DOT_CLASS[row.tone])} />
                                                <span className="min-w-0 flex-1 break-words">{row.text}</span>
                                                {row.percentText && (
                                                    <span className="shrink-0 tabular-nums text-muted-foreground">{row.percentText}</span>
                                                )}
                                            </li>
                                        ))}
                                    </ul>
                                )}
                            </div>
                            {activeView ? (
                                <BaselineComparisonCard
                                    // 报告身份跟着结果走：换一份报告就是另一张卡片，
                                    // 上一份选的「用哪个基准重算」不会带过来。
                                    reportKey={report.result_id ?? report.finished_at ?? ''}
                                    view={activeView}
                                    recompareActive={recompareView !== null}
                                    catalog={hlwyCatalog?.baselines ?? []}
                                    onRecompare={recompareWith}
                                    recomparePending={recompareHlwy.isPending}
                                    recompareError={
                                        recompareHlwy.error
                                            ? recompareHlwy.error instanceof Error
                                                ? recompareHlwy.error.message
                                                : String(recompareHlwy.error)
                                            : ''
                                    }
                                    onRestoreOriginal={() => setRecompare(null)}
                                    saveEligibility={hlwySaveCheck}
                                    onSave={saveHlwyResult}
                                    saving={saveHlwyBaseline.isPending}
                                    onRerun={rerunHlwy}
                                    onExportFull={exportHlwyFull}
                                    onExportLegacy={exportHlwyLegacy}
                                    canExportLegacy={!!activeView.rawNumbers}
                                />
                            ) : (
                            <>
                            <div data-slot="region" className="grid grid-cols-3 gap-2 rounded-2xl bg-surface-region p-4">
                                <div className="min-w-0">
                                    <p className="text-[11px] text-muted-foreground">已完成检查</p>
                                    <p className="mt-1 break-words text-2xl font-semibold tabular-nums">{auditView?.results.length ?? 0}</p>
                                </div>
                                <div className="min-w-0">
                                    <p className="text-[11px] text-muted-foreground">需要复核</p>
                                    <p className={cn('mt-1 break-words text-2xl font-semibold tabular-nums', warnCount > 0 && 'text-amber-700 dark:text-amber-400')}>{warnCount}</p>
                                </div>
                                <div className="min-w-0">
                                    <p className="text-[11px] text-muted-foreground">耗时</p>
                                    <p className="mt-1 break-words text-2xl font-semibold tabular-nums">{formatDuration(report.duration_ms)}</p>
                                </div>
                            </div>
                            {fingerprint && (
                                <FingerprintCard
                                    summary={fingerprint}
                                    declared={report.model || report.upstream_model}
                                    onRetest={retestFingerprint}
                                    retesting={enqueueAudit.isPending}
                                />
                            )}
                            {/* 渠道来源：observed>0 才出，看不够样本时宁可不说。 */}
                            {provenance && <ProvenanceCard view={provenance} />}
                            <div className="flex h-1.5 overflow-hidden rounded-full bg-muted">
                                {rows.map((row) => (
                                    <span
                                        key={row.meta.id}
                                        className={cn(
                                            'flex-1',
                                            row.tone === 'warn' && 'bg-amber-500',
                                            row.tone === 'info' && 'bg-muted-foreground/40',
                                            row.tone === 'pass' && 'bg-primary',
                                            row.tone === 'fail' && 'bg-destructive/70',
                                            row.tone === 'skip' && 'bg-border',
                                        )}
                                    />
                                ))}
                            </div>
                            <div className="flex items-center justify-between text-xs text-muted-foreground">
                                <span>检查结果</span>
                                <span>点按行查看证据</span>
                            </div>
                            <div data-slot="region" className="overflow-hidden rounded-2xl bg-surface-region p-2">
                                {rows.map((row) => {
                                    const Icon = row.meta.icon;
                                    return (
                                        <button
                                            key={row.meta.id}
                                            type="button"
                                            onClick={() => setOpenRow(row)}
                                            className={cn(
                                                'flex w-full min-w-0 items-center gap-3 rounded-xl px-2 py-3 text-left transition-colors hover:bg-raised',
                                                row.tone === 'warn' && 'bg-amber-500/8',
                                            )}
                                        >
                                            <Icon className="size-4 shrink-0 text-muted-foreground" />
                                            <span className="min-w-0 flex-1">
                                                <span className="block text-sm font-medium">{row.meta.name}</span>
                                                <span className="block min-w-0 break-all text-xs text-muted-foreground">{probeReasonLabel(row.reason) || row.meta.desc}</span>
                                            </span>
                                            <span className={cn(
                                                'shrink-0 rounded-full px-2 py-0.5 text-[11px]',
                                                row.tone === 'warn' && 'bg-amber-500/15 text-amber-800 dark:text-amber-300',
                                                row.tone === 'pass' && 'bg-primary/15 text-primary',
                                                row.tone === 'info' && 'bg-muted text-muted-foreground',
                                                row.tone === 'fail' && 'bg-destructive/10 text-destructive',
                                                row.tone === 'skip' && 'bg-muted text-muted-foreground',
                                            )}>
                                                {row.status}
                                            </span>
                                            <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
                                        </button>
                                    );
                                })}
                            </div>
                            <p className="break-words text-xs leading-5 text-muted-foreground">
                                {report.report.disclaimer || '检查结果提供参考，不等同模型真实性证明；身份、词元、签名仅为线索。'}
                            </p>
                            </>
                            )}
                        </div>
                    )}
                </section>
    );
}
