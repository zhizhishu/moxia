import { useLocale, useTranslations } from 'next-intl';
import type { CreativeItem, CreativeCommand } from '@/api/endpoints/model-audit';
import { active, generationOf, retryable, secondsToRetry, terminal } from './creative-control-model';
import { Button } from '@/components/ui/button';

export function useCreativeMeta() {
    const t = useTranslations('modelAudit.pelican');
    const number = new Intl.NumberFormat(useLocale().replace(/_/g,'-'));
    return (i: CreativeItem) => {
        const parts: string[] = [];
        if (i.duration_ms > 0) parts.push(t('seconds', {count: Math.max(1, Math.round(i.duration_ms / 1000))}));
        const tokens = (i.input_tokens || 0) + (i.output_tokens || 0);
        if (tokens > 0) parts.push(t('tokens', {count: number.format(tokens)}));
        else if (terminal(i.status)) parts.push(t('unknownUsage'));
        const effort = i.reasoning_effort;
        const eff = i.effective_reasoning_effort;
        if (effort) parts.push(t('effort') + ': ' + effort + (eff && eff !== effort ? ' → ' + eff : ''));
        if (typeof i.reasoning_tokens === 'number') parts.push(t('thinkingTokens', {count: number.format(i.reasoning_tokens)}));
        return parts.join(' · ');
    };
}
export function CreativeStatusText({ item: i, now }: { item: CreativeItem; now: number }) {
    const t = useTranslations('modelAudit.pelican');
    const known = active(i.status) || terminal(i.status);
    const position = i.queue_position;
    const left = secondsToRetry(i.next_retry_at, now);
    const reason = i.wait_reason ?? '';
    const recognized = ['rate_limited','upstream_5xx','network_error','slot_busy','invalid_output'].includes(reason);
    return <div className="min-w-0 space-y-1 break-words">
        {(i.status !== 'timeout' || !i.error) && <p>{known ? t(i.status) : t('unknownState')}</p>}
        {i.status === 'pending' && Number.isSafeInteger(position) && position! > 0 && (
            <p>{position === 1 ? t('queueNext') : t('queueAhead', {count: position! - 1})}</p>)}
        {i.status === 'retry_wait' && <>
            {typeof i.retry_count === 'number' && typeof i.max_retries === 'number' &&
                <p>{t('retryNo', {k: i.retry_count, max: i.max_retries})}</p>}
            {recognized && <p>{t(reason)}</p>}
            <p>{left !== null && left > 0 ? t('eligibleIn', {seconds: left}) : t('awaitScheduler')}</p>
        </>}
        {i.stop_requested && active(i.status) && <p>{t('stopping')}</p>}
        {(i.finish_reason === 'length' || i.artifact_truncated) && <p>{t('truncated')}</p>}
        {i.raw_storage_truncated && <p>{t('rawTruncated')}</p>}
        {i.error && <p className="max-h-24 overflow-y-auto">{i.error}</p>}
    </div>;
}
export function CreativeItemControls({ item, enabled, mode, remaining, issue, busy }: {
    item: CreativeItem; enabled: boolean; mode?: string; remaining?: number;
    issue: (cmd: CreativeCommand) => void; busy: boolean;
}) {
    const t = useTranslations('modelAudit.pelican');
    if (!enabled || item.status === 'done' || (!active(item.status) && !terminal(item.status))) return null;
    const retry = retryable(item.status) || item.status === 'canceled';
    const disabled = busy || (retry ? mode === 'paused' || (remaining ?? 0) < 1 : !!item.stop_requested);
    const label = t(retry ? 'redraw' : 'cancelItem');
    return <Button variant="outline" size="sm" className="min-h-11 min-w-11 whitespace-normal" disabled={disabled}
        aria-label={label + ': ' + item.model + ' #' + item.id}
        onClick={() => issue({ round: item.round_id, id: item.id, generation: generationOf(item), action: retry ? 'retry' : 'cancel' })}>
        {label}
    </Button>;
}
