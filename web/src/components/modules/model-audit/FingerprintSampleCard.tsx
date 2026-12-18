'use client';

import { useTranslations } from 'next-intl';
import type { FingerprintSample } from './fingerprint';

export function FingerprintSampleCard({ sample }: { sample: FingerprintSample }) {
    const t = useTranslations('modelAudit.fingerprint.detail');
    const rows = sample.attempts ?? [];
    return (
        <article className="min-w-0 space-y-1 rounded-xl bg-raised px-3 py-2 text-xs">
            <h4 className="font-medium">{t('sample', { n: sample.index + 1 })} · {sample.language || t('unspecified')}</h4>
            <p>{t(`reason.${sample.state ?? 'unclassified'}`)}</p>
            <p className="text-muted-foreground">{t('limits', { target: sample.expected ?? '—', min: sample.minimum ?? '—' })}</p>
            {sample.anomalous && <p>{t('anomalous')}</p>}
            <details>
                <summary className="flex min-h-11 cursor-pointer items-center">{t('attempts', { n: rows.length })}</summary>
                <div className="space-y-1 break-words">
                    <p>{t('settings', { model: sample.requestedModel || '—', target: sample.configuredTarget || '—', limit: sample.requestedLimit ?? '—' })}</p>
                    <p className="text-muted-foreground">{t('wire')}</p>
                    <ol className="space-y-1">
                        {rows.map(a => (
                            <li className="border-t border-border py-1" key={a.ordinal}>
                                #{a.ordinal} · {t(`reason.${a.reason}`)}{a.status !== undefined && ' · HTTP ' + a.status}
                                {a.elapsedMs !== undefined && ' · ' + a.elapsedMs + ' ms'}
                                {a.parsed !== undefined && <p>{t('parsed', { n: a.parsed })}</p>}
                                {a.finish && <p>finish_reason: {a.finish}</p>}
                                {(a.prompt !== undefined || a.completion !== undefined || a.reasoning !== undefined) &&
                                    <p>{t('usage', { p: a.prompt ?? '—', c: a.completion ?? '—', r: a.reasoning ?? '—' })}</p>}
                            </li>
                        ))}
                    </ol>
                </div>
            </details>
        </article>
    );
}
