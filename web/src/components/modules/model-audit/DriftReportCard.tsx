'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { useDriftCompare } from '@/api/endpoints/model-audit';
import type { DriftCompareResponse } from '@/api/endpoints/model-audit';
import { baselineIdFor, driftLogprobs, driftPercent, readDriftReport } from './drift-model';

const num = (n: unknown) => typeof n === 'number' && Number.isFinite(n) ? n.toFixed(4) : '—';
const pp = (n: number) => Number.isFinite(n) ? (n > 0 ? '+' : '') + (100 * n).toFixed(1) : '—';

function LogEvidence({ log }: { log: ReturnType<typeof driftLogprobs> }) {
    const t = useTranslations('modelAudit.drift');
    if (log.status === 'off') return <span>{t('notRequested')}</span>;
    if (log.captured === 0) {
        if (log.status === 'unsupported_protocol') return <span>{t('unsupported')}</span>;
        if (log.status === 'unsupported_upstream') return <span>{t('upstreamNoLog')}</span>;
        if (log.status === 'invalid') return <span>{t('invalidLog')}</span>;
        return <span>{t('missingLog')}</span>;
    }
    return <span>
        {t('top1')}: {log.top1 === null ? '—' : driftPercent(log.top1)}
        {' · '}{t('entropy')}: {num(log.entropy)}
    </span>;
}

function Comparison({ data }: { data: DriftCompareResponse }) {
    const t = useTranslations('modelAudit.drift');
    const c = data.comparison;
    if (!c.compatible) return <p role="status">{t('incompatible')}: {c.incompatibility_reason || '—'}</p>;
    return (
        <div className="space-y-2 rounded-lg border p-3" role="status">
            <p>{t('baseline')} #{data.baseline_result_id} · {data.baseline_channel} · {data.baseline_model}</p>
            <p>{t('candidate')} #{data.candidate_result_id} · {data.candidate_channel} · {data.candidate_model}</p>
            {c.headline && <p className="font-medium">{c.headline}</p>}
            <p>{t('paired', { count: c.paired_count, improved: c.improved, regressed: c.regressed })}</p>
            <p>{t('delta', { base: driftPercent(c.baseline_pass_rate), candidate: driftPercent(c.candidate_pass_rate),
                delta: pp(c.delta_pass_rate) })}</p>
            <p>{t('descriptiveP')}: {num(c.mcnemar_p)}</p>
            <p>{t('entropyDelta')}: {num(c.entropy_delta)} · {t('top1Delta')}: {c.top1_prob_delta == null ? '—' : pp(c.top1_prob_delta)}</p>
            {!!c.pairs?.length && (
                <details><summary className="cursor-pointer">{t('pairs')}</summary>
                    <ul>{c.pairs.map((pair, i) => <li className="mt-1" key={pair.question_id + ':' + i}>
                        {pair.question_id}: {pair.baseline_passed ? t('pass') : t('nonpass')}
                        {' → '}{pair.candidate_passed ? t('pass') : t('nonpass')}
                        {pair.baseline_reason && <span> · {t('baseline')}: {pair.baseline_reason}</span>}
                        {pair.candidate_reason && <span> · {t('candidate')}: {pair.candidate_reason}</span>}
                    </li>)}</ul>
                </details>
            )}
            <p className="text-muted-foreground">{c.disclaimer || t('disclaimer')}</p>
        </div>
    );
}

function CompareControl({ resultId }: { resultId: number }) {
    const t = useTranslations('modelAudit.drift');
    const [rawId, setRawId] = useState('');
    const compare = useDriftCompare();
    const baseline = baselineIdFor(resultId, rawId);
    const reply = compare.data;
    return (
        <section className="space-y-2 border-t pt-3">
            <h4 className="font-medium">{t('compare')}</h4>
            <p>{t('offline')}</p>
            <label className="block">{t('baselineId')}
                <input className="mt-1 block min-h-11 w-full rounded border bg-background px-2" type="text"
                    inputMode="numeric" value={rawId} disabled={compare.isPending}
                    onChange={e => { setRawId(e.target.value); compare.reset(); }} />
            </label>
            <button className="min-h-11 rounded border px-3 disabled:opacity-50" type="button"
                disabled={!baseline || compare.isPending}
                onClick={() => { if (baseline) compare.mutate({ result_id: resultId, baseline_result_id: baseline }); }}>
                {compare.isPending ? t('comparing') : t('compare')}
            </button>
            {rawId.trim() !== '' && !baseline && <p>{t('badId')}</p>}
            {compare.error && <p role="alert">{compare.error.message}</p>}
            {reply && reply.candidate_result_id === resultId && reply.baseline_result_id === baseline &&
                <Comparison data={reply} />}
        </section>
    );
}

export function DriftReportCard({ report, resultId }: { report: unknown; resultId?: number | null }) {
    const t = useTranslations('modelAudit.drift');
    const r = readDriftReport(report);
    if (!r) return <p role="alert">{t('badReport')}</p>;
    return (
        <article className="min-w-0 space-y-3 rounded-xl border p-4 text-sm [overflow-wrap:anywhere]">
            <h3 className="font-semibold">{t('title')}{resultId ? ' #' + resultId : ''}</h3>
            <p>{t('disclaimer')}</p>
            <p>{r.channel} · {t('requested')}: {r.requested || '—'} · {t('upstream')}: {r.upstream || '—'}</p>
            <p className="text-xs text-muted-foreground">{r.suite} · SHA-256: {r.hash}</p>
            <p>{t('run', { execution: r.execution, started: r.started, planned: r.planned, repeats: r.repeats })}</p>
            <p className="font-semibold">{t('score', { passed: r.passed, total: r.total,
                rate: r.total ? driftPercent(r.passRate) : '—' })}</p>
            <p>{t('interval')}: {r.total ? driftPercent(r.low) + ' – ' + driftPercent(r.high) : '—'}</p>
            <p>{t('counts', { invalid: r.invalid, failed: r.failed, truncated: r.truncated })}</p>
            <div className="flex flex-wrap gap-2">
                {r.categories.map(c => <span className="rounded border px-2" key={c.name}>
                    {c.name}: {c.passed}/{c.total}
                </span>)}
            </div>
            <div>
                <p><LogEvidence log={r.log} /></p>
                {r.wanted && <p>{t('coverage', { count: r.log.captured, total: r.total })}</p>}
            </div>
            <details>
                <summary className="cursor-pointer font-medium">{t('items')} ({r.items.length})</summary>
                <ol className="space-y-2 pt-2">{r.items.map(i => (
                    <li className="space-y-1 border-t pt-2" key={i.id + ':' + i.repeat}>
                        <p>{i.id} · {t('roundIndex', { n: i.repeat })} · {i.passed ? t('pass') : t('nonpass')}
                            {i.invalid && ' · ' + t('invalid')}{i.failed && ' · ' + t('failed')}
                            {i.truncated && ' · ' + t('truncated')}</p>
                        {i.reason && <p>{i.reason}</p>}
                        {i.excerpt && <blockquote className="whitespace-pre-wrap">{i.excerpt}</blockquote>}
                        <p className="text-xs">{i.finish || '—'} · {i.latency ?? '—'} ms</p>
                        {r.wanted && <LogEvidence log={driftLogprobs(true, {
                            ...i.metrics, captured: i.metrics?.captured_tokens,
                        })} />}
                    </li>
                ))}</ol>
            </details>
            {typeof resultId === 'number' && Number.isSafeInteger(resultId) && resultId > 0 &&
                (r.execution === 'complete' && r.total === r.planned && r.started === r.planned
                    ? <CompareControl key={resultId} resultId={resultId} />
                    : <p className="text-muted-foreground">{t('incompleteRun')}</p>)}
        </article>
    );
}
