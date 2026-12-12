'use client';

import type { RelayLog } from '@/api/endpoints/log';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { PASSIVE_REASON_PROBE_KEY, passiveReasonLabelKey, sortPassiveHints, type passiveVerdict } from '../../../../lib/passive-verdict';
import { describeProbeEvidence } from '../probe-evidence';
import type { CardTranslations } from './presentation';

const PASSIVE_NEUTRAL_CLASS = 'border-border/60 bg-muted/30 font-normal text-muted-foreground';
const PASSIVE_SUSPICIOUS_CLASS = 'border-amber-500/40 bg-amber-500/10 font-normal text-amber-700 dark:text-amber-300';

/** Evidence is local to this row; this renderer makes no HTTP requests. */
export function renderPassiveBadge(log: RelayLog, passiveVerdictResult: ReturnType<typeof passiveVerdict>, t: CardTranslations) {
    const source = log.passive_source;
    const hasSourceEvidence = Boolean(source && (
        (source.anthropic_score ?? 0) > 0 || (source.counter_evidence?.length ?? 0) > 0 || (source.signals?.length ?? 0) > 0
    ));
    const summary = log.passive_summary;
    const passiveHints = sortPassiveHints(source?.hints);
    const headerFamilies = source?.header_families ?? [];
    const probes = log.passive_probes ?? [];
    const passiveBadgeLabel = !passiveVerdictResult ? '' : passiveVerdictResult.kind === 'clean'
        ? t(summary?.status === 'not_applicable' ? 'passiveBodyNotEvaluated' : 'passiveVerdictClean')
        : t('passiveVerdictSuspicious', {
            reason: passiveVerdictResult.reasons.length > 0 ? t(passiveReasonLabelKey(passiveVerdictResult.reasons[0])) : t(PASSIVE_REASON_PROBE_KEY),
        });
    const passiveBadgeClass = passiveVerdictResult && passiveVerdictResult.kind === 'suspicious' ? PASSIVE_SUSPICIOUS_CLASS : PASSIVE_NEUTRAL_CLASS;
    return passiveVerdictResult ? (
        <Popover>
            <PopoverTrigger asChild>
                <Badge variant="outline" role="button" tabIndex={0} data-compact="true" onClick={(e) => e.stopPropagation()}
                    onKeyDown={(e) => {
                        e.stopPropagation();
                        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); e.currentTarget.click(); }
                    }} className={cn('min-h-0 min-w-0 cursor-pointer overflow-visible whitespace-normal px-2 py-0 text-xs', passiveBadgeClass)}>
                    {passiveBadgeLabel}
                </Badge>
            </PopoverTrigger>
            <PopoverContent align="start" className="w-80 space-y-2 p-3 text-xs" onClick={(e) => e.stopPropagation()}>
                <div className="space-y-1">
                    <p className="font-medium text-foreground">{passiveBadgeLabel}</p>
                    <p className="text-[11px] leading-5 text-muted-foreground">{t('passiveExplain')}</p>
                </div>
                {passiveHints.length > 0 && (
                    <div className="border-t border-border pt-2">
                        <ul className="space-y-1">
                            {passiveHints.map((hint, index) => (
                                <li key={`${hint.code}-${index}`}>
                                    <p className="leading-5">{t(passiveReasonLabelKey(hint.code))}</p>
                                    {hint.evidence && <p className="break-all font-mono text-[11px] text-muted-foreground">{hint.evidence}</p>}
                                </li>
                            ))}
                        </ul>
                    </div>
                )}
                {headerFamilies.length > 0 && (
                    <div className="border-t border-border pt-2">
                        <div className="text-muted-foreground">{t('passiveHeaderFamilies')}</div>
                        <p className="mt-1 break-all font-mono text-[11px]">{headerFamilies.join(' · ')}</p>
                    </div>
                )}
                {summary && summary.status === 'insufficient_evidence' && (
                    <>
                        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 border-t border-border pt-2">
                            <span className="text-muted-foreground">{t('passiveStatus')}</span><span>{t('passiveStatusInsufficient')}</span>
                            <span className="text-muted-foreground">{t('passiveVersion')}</span><span className="tabular-nums">{summary.version}</span>
                            {summary.language && <><span className="text-muted-foreground">{t('passiveLanguage')}</span><span>{summary.language}</span></>}
                        </div>
                        {summary.features && (
                            <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 border-t border-border pt-2">
                                <span className="text-muted-foreground">{t('passiveFeatureChars')}</span><span className="tabular-nums">{summary.features.chars}</span>
                                <span className="text-muted-foreground">{t('passiveFeatureLines')}</span><span className="tabular-nums">{summary.features.lines}</span>
                                <span className="text-muted-foreground">{t('passiveFeatureParagraphs')}</span><span className="tabular-nums">{summary.features.paragraphs}</span>
                                <span className="text-muted-foreground">{t('passiveFeatureCodeBlocks')}</span><span className="tabular-nums">{summary.features.code_blocks}</span>
                                <span className="text-muted-foreground">{t('passiveFeatureCodeRatio')}</span><span className="tabular-nums">{Number(summary.features.code_ratio).toFixed(2)}</span>
                                <span className="text-muted-foreground">{t('passiveFeatureMarkdownLines')}</span><span className="tabular-nums">{summary.features.markdown_lines}</span>
                                {typeof summary.features.upstream_fingerprint_present === 'boolean' && (
                                    <><span className="text-muted-foreground">{t('passiveFeatureFingerprint')}</span><span>{summary.features.upstream_fingerprint_present ? t('passiveFingerprintPresent') : t('passiveFingerprintAbsent')}</span></>
                                )}
                                {summary.features.service_tier && <><span className="text-muted-foreground">{t('passiveFeatureServiceTier')}</span><span className="font-mono">{summary.features.service_tier}</span></>}
                            </div>
                        )}
                    </>
                )}
                {summary && summary.status === 'not_applicable' && (
                    <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 border-t border-border pt-2">
                        <span className="text-muted-foreground">{t('passiveStatus')}</span><span>{t('passiveStatusNotApplicable')}</span>
                        <span className="text-muted-foreground">{t('passiveReason')}</span><span className="break-all">{summary.reason}</span>
                    </div>
                )}
                {hasSourceEvidence && source && (
                    <>
                        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 border-t border-border pt-2">
                            <span className="text-muted-foreground">Anthropic</span><span className="tabular-nums">{source.anthropic_score ?? 0}</span>
                        </div>
                        {(source.signals?.length ?? 0) > 0 && (
                            <div className="border-t border-border pt-2">
                                <div className="text-muted-foreground">{t('passiveSourceSignals')}</div>
                                <ul className="mt-1 space-y-1">{source.signals!.map((sig) => <li key={sig} className="break-all font-mono text-[11px]">{sig}</li>)}</ul>
                            </div>
                        )}
                        {(source.counter_evidence?.length ?? 0) > 0 && (
                            <div className="border-t border-border pt-2">
                                <div className="text-muted-foreground">{t('passiveSourceCounter')}</div>
                                <ul className="mt-1 space-y-1">{source.counter_evidence!.map((item) => <li key={item} className="break-all font-mono text-[11px]">{item}</li>)}</ul>
                            </div>
                        )}
                    </>
                )}
                {probes.length > 0 && (
                    <div className="space-y-2 border-t border-border pt-2">
                        <p className="font-medium text-foreground">这条日志里对不上的地方</p>
                        <p className="text-[11px] leading-5 text-muted-foreground">
                            以下都是只用这条日志本身算出来的，没有额外请求、没有消耗 token。
                            有命中值得去查；没有命中也不代表模型是真的。
                        </p>
                        <ul className="space-y-2">
                            {probes.map((probe, index) => {
                                const rows = describeProbeEvidence(probe.code, probe.evidence);
                                return (
                                    <li key={`${probe.code}-${index}`} className="rounded-lg border border-border px-3 py-2">
                                        <p className="leading-5">{probe.title}</p>
                                        <p className="mt-1 text-[11px] text-muted-foreground">
                                            置信度：{probe.confidence === 'high' ? '高' : probe.confidence === 'medium' ? '中' : probe.confidence === 'low' ? '低' : '未评估（旧数据）'}
                                        </p>
                                        {rows.length > 0 && (
                                            <div className="mt-2 space-y-1 text-[11px] text-muted-foreground">
                                                {rows.map((row) => (
                                                    <div key={row.label} className="flex flex-wrap items-baseline gap-x-2">
                                                        <span className="shrink-0">{row.label}</span><span className="font-mono tabular-nums text-foreground">{row.value}</span>
                                                        {row.formula && <span className="text-muted-foreground/70">（{row.formula}）</span>}
                                                    </div>
                                                ))}
                                            </div>
                                        )}
                                    </li>
                                );
                            })}
                        </ul>
                    </div>
                )}
                <p className="border-t border-border pt-2 text-[11px] leading-5 text-muted-foreground/80">{t('passiveVerdictCaveat')}</p>
            </PopoverContent>
        </Popover>
    ) : null;
}
