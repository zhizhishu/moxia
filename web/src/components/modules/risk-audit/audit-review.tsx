'use client';

import { useEffect, useState, type ReactNode } from 'react';
import { apiClient } from '@/api/client';
import { btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { normalizePresetLocale } from './rule-presets';

const labels = ['correct', 'false_positive', 'false_negative', 'uncertain'] as const;
type ReviewLabel = typeof labels[number] | '';
type Review = { record_id: number; label: ReviewLabel; note: string };
const endpoint = '/api/v1/request-audit/reviews';
// Reopening the same row must not race a preceding write. Keep only
// in-flight work; no feedback or per-admin read cache survives completion.
const writing = new Map<number, Promise<Review>>();
const copy = {
    zh_hans: {
        title: '人工复核', original: '原判', close: '收起复核', correct: '判定正确', false_positive: '错拦', false_negative: '漏拦', uncertain: '不确定',
        note: '备注（选填）', save: '保存反馈', clear: '清除反馈', saved: '已保存', cleared: '已清除', saving: '保存中…',
        scope: '仅自己可见，不改原判、不解禁。', loading: '读取反馈中…', failed: '读取反馈失败', retry: '重试', saveFailed: '保存失败，请重试。',
    },
    zh_hant: {
        title: '人工複核', original: '原判', close: '收起複核', correct: '判定正確', false_positive: '誤攔', false_negative: '漏攔', uncertain: '不確定',
        note: '備註（選填）', save: '儲存回饋', clear: '清除回饋', saved: '已儲存', cleared: '已清除', saving: '儲存中…',
        scope: '僅自己可見，不改原判、不解禁。', loading: '讀取回饋中…', failed: '讀取回饋失敗', retry: '重試', saveFailed: '儲存失敗，請重試。',
    },
    en: {
        title: 'Manual review', original: 'Original verdict', close: 'Close review', correct: 'Correct', false_positive: 'False positive', false_negative: 'False negative', uncertain: 'Unsure',
        note: 'Note (optional)', save: 'Save feedback', clear: 'Clear feedback', saved: 'Saved', cleared: 'Cleared', saving: 'Saving…',
        scope: 'Private to you. Does not change the verdict or lift a block.', loading: 'Loading feedback…', failed: 'Could not load feedback', retry: 'Retry', saveFailed: 'Could not save. Try again.',
    },
};

function publishSelection(id: number | null) {
    window.dispatchEvent(new CustomEvent('moxia:audit-selection', { detail: id }));
}

function validateReview(review: Review, id: number) {
    if (review.record_id !== id || typeof review.note !== 'string' || (review.label !== '' && !labels.includes(review.label))) {
        throw new Error('Invalid review');
    }
    return review;
}

type ReviewProps = {
    recordId: number;
    verdict: string;
    sample?: string;
    stage?: string;
    locale: string;
    onClose: () => void;
    children?: ReactNode;
};

// Only the open record owns the selection and its private feedback. No shared query cache.
export function AuditReview({ recordId, verdict, sample, stage, locale, onClose, children }: ReviewProps) {
    const text = copy[normalizePresetLocale(locale)];
    useEffect(() => {
        publishSelection(recordId);
        if (typeof document !== 'undefined') {
            document.querySelector(`[data-audit-review="${recordId}"]`)?.scrollIntoView({ block: 'start' });
        }
        return () => publishSelection(null);
    }, [recordId]);

    return (
        <section aria-label={text.title} data-audit-review={recordId} className="min-w-0 scroll-mt-2 space-y-4 py-4 text-sm [overflow-wrap:anywhere]">
            <div className="flex flex-wrap items-center gap-2">
                <strong className="text-base">{text.title} #{recordId}</strong>
                <button type="button" className="ml-auto min-h-11 px-2 text-muted-foreground" onClick={onClose}>{text.close}</button>
            </div>
            <div className="grid min-w-0 gap-6 lg:grid-cols-[minmax(0,1fr)_minmax(18rem,0.8fr)] lg:gap-8">
                <div className="min-w-0 space-y-4">
                    {sample && <blockquote className="whitespace-pre-wrap text-base font-medium leading-relaxed">{sample}</blockquote>}
                    <div className="flex flex-wrap items-baseline gap-4"><span className="text-muted-foreground">{text.original}</span><strong>{verdict}</strong><span className="text-muted-foreground">{stage}</span></div>
                    {children}
                </div>
                <Feedback key={recordId} recordId={recordId} locale={locale} />
            </div>
        </section>
    );
}

function Feedback({ recordId, locale }: Pick<ReviewProps, 'recordId' | 'locale'>) {
    const text = copy[normalizePresetLocale(locale)];
    const [attempt, setAttempt] = useState(0);
    const [stored, setStored] = useState<Review | null>(null);
    const [label, setLabel] = useState<ReviewLabel>('');
    const [note, setNote] = useState('');
    const [status, setStatus] = useState<'loading' | 'failed' | 'ready' | 'saving' | 'saved' | 'cleared' | 'saveFailed'>('loading');

    useEffect(() => {
        let active = true;
        const load = () => apiClient.get<Review>(`${endpoint}/${recordId}`);
        const pending = writing.get(recordId);
        const result = pending ? pending.then(load, load) : load();
        result.then((data) => {
            if (!active) return;
            const review = validateReview(data, recordId);
            setStored(review);
            setLabel(review.label);
            setNote(review.note);
            setStatus('ready');
        }).catch(() => { if (active) setStatus('failed'); });
        return () => { active = false; };
    }, [attempt, recordId]);

    if (status === 'failed') return (
        <div role="alert" className="flex items-center gap-2 text-destructive">
            {text.failed}
            <button type="button" className={cn(btn, 'max-md:min-h-11')} onClick={() => { setStatus('loading'); setAttempt((n) => n + 1); }}>{text.retry}</button>
        </div>
    );
    if (!stored) return <p role="status">{text.loading}</p>;

    const saving = status === 'saving';
    const changed = label !== stored.label || note !== stored.note;
    const length = Array.from(note).length;
    const canSave = label !== '' && changed && length <= 240;
    const save = async (clear: boolean) => {
        if (saving || (clear ? !stored.label : !canSave)) return;
        const body: Review = { record_id: recordId, label: clear ? '' : label, note: clear ? '' : note };
        setStatus('saving');
        const request = apiClient.post<Review>(endpoint, body);
        writing.set(recordId, request);
        try {
            const review = validateReview(await request, recordId);
            setStored(review);
            setLabel(review.label);
            setNote(review.note);
            setStatus(review.label ? 'saved' : 'cleared');
        } catch {
            setStatus('saveFailed');
        } finally {
            if (writing.get(recordId) === request) writing.delete(recordId);
        }
    };

    return (
        <fieldset disabled={saving} className="min-w-0 space-y-4">
            <legend className="mb-2 text-xs text-muted-foreground">{text.scope}</legend>
            <div className="divide-y divide-border/60">
                {labels.map((value) => (
                    <button key={value} type="button" aria-pressed={label === value}
                        className="flex min-h-11 w-full items-center gap-3 py-2 text-left text-sm aria-pressed:font-semibold before:size-4 before:shrink-0 before:rounded-full before:border before:border-muted-foreground aria-pressed:before:border-[5px] aria-pressed:before:border-primary"
                        onClick={() => { setLabel(value); setStatus('ready'); }}>
                        {text[value]}
                    </button>
                ))}
            </div>
            <label className="block min-w-0 max-md:pr-12">
                <span className="flex justify-between gap-2 text-muted-foreground">{text.note}<span>{length}/240</span></span>
                <textarea rows={1} value={note} className="mt-2 block min-h-11 w-full resize-y rounded-lg border border-input bg-transparent p-2 text-base [field-sizing:content] md:text-sm"
                    onChange={(event) => { setNote(Array.from(event.target.value).slice(0, 240).join('')); setStatus('ready'); }} />
            </label>
            <div className="flex flex-wrap items-center gap-2 max-md:pr-12">
                <button type="button" className="order-last ml-auto min-h-11 rounded-xl bg-primary px-4 text-sm font-medium text-primary-foreground disabled:opacity-50" disabled={!canSave} onClick={() => void save(false)}>{text.save}</button>
                {stored.label && <button type="button" className="min-h-8 px-2 text-muted-foreground max-md:min-h-11" onClick={() => void save(true)}>{text.clear}</button>}
                {status === 'saveFailed' ? <span role="alert" className="text-destructive">{text.saveFailed}</span> : null}
                {status === 'saved' || status === 'cleared' || status === 'saving' ? <span role="status">{text[status]}</span> : null}
            </div>
        </fieldset>
    );
}
