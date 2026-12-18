import { useLocale, useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { SearchableSelect } from '@/components/ui/searchable-select';
import type { CreativeCommand, CreativeProgress, CreativeRound, RoundAction } from '@/api/endpoints/model-audit';
import { mayRound, retryable, terminal } from './creative-control-model';

export function CreativeRoundToolbar({ rounds, roundId, select, progress: p, enabled, remaining, issue, read, clear, sync, failure, busy }: {
    rounds: CreativeRound[]; roundId: string; select: (v: string) => void; progress?: CreativeProgress;
    enabled: boolean; remaining?: number; issue: (cmd: CreativeCommand) => void; read: () => void;
    clear: () => void; sync: number; failure: boolean; busy: boolean;
}) {
    const t = useTranslations('modelAudit.pelican');
    const locale = useLocale().replace(/_/g,'-');
    const round = rounds.find(r => r.round_id === roundId);
    const label = (r: CreativeRound) => {
        const date = new Date(r.created_at);
        return (Number.isFinite(+date) ? date.toLocaleString(locale) + ' · ' : '') + t('cards', {count:r.total});
    };
    const rows = p?.items ?? [];
    const statuses = ['done', 'invalid', 'failed', 'timeout', 'canceled', 'running', 'retry_wait', 'paused', 'pending'] as const;
    return <section className="space-y-2 px-1">
        <div className="flex flex-wrap items-center gap-2">
            <h3 tabIndex={-1} id="creative-round-title" className="min-w-0 flex-1 text-base font-semibold max-sm:basis-full">
                {round ? label(round) : failure ? t('readError') : t('history')}</h3>
            {rounds.length > 0 && <SearchableSelect value={roundId} onValueChange={select}
                options={rounds.map(r => ({value:r.round_id, label:label(r) + (r.pinned ? ' · ★' + r.pinned : ''), keywords:r.prompt}))}
                placeholder={t('history')} searchPlaceholder={t('searchTopic')} emptyText={t('noMatch')}
                className="h-11 w-56 text-xs max-sm:min-w-0 max-sm:flex-1" />}
            <Button size="sm" variant="ghost" onClick={read} className="min-h-11">{t('refresh')}</Button>
        </div>
        {round?.prompt && <details className="min-w-0 text-xs text-muted-foreground">
            <summary className="flex min-h-11 cursor-pointer items-center"><span className="truncate">{t('topic')}: {round.prompt}</span></summary>
            <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{round.prompt} {round.reasoning_effort}</p>
        </details>}
        {sync > 0 && <p className="text-xs text-muted-foreground">{t('synced', {time:new Date(sync).toLocaleTimeString(locale)})}</p>}
        {failure && <p role="alert">{t('readError')}</p>}
        {p && <>
            <p aria-live="polite" aria-atomic="true" className="text-sm">
                {t('finished', {count:rows.filter(i=>terminal(i.status)).length, total:rows.length})}
                {statuses.filter(s=>(p.counts?.[s] ?? 0)>0).map(s=><span key={s}> · {t(s)} {p.counts[s]}</span>)}
            </p>
            <p className="text-xs text-muted-foreground">{t('attemptsUnknown')}</p>
            <p className="text-xs text-muted-foreground">{t(p.auto_retry_invalid ? 'policyOn' : 'policyOff')}</p>
            <div className="flex flex-wrap gap-2">
                {(['pause','resume','cancel','retry-failed'] as const).filter(a=>p.allowed_actions.includes(a)).map((a: RoundAction) => (
                    <Button key={a} className="min-h-11 min-w-11 whitespace-normal" size="sm"
                        variant={a === 'cancel' ? 'destructive' : 'outline'}
                        disabled={!enabled || busy || !mayRound(p,a,remaining)}
                        onClick={() => issue({round:roundId, action:a, revision:p.revision})}>
                        {a === 'retry-failed' ? t('retryFailed', {count:rows.filter(i=>retryable(i.status)).length}) : t(a)}
                    </Button>))}
            </div>
        </>}
        <Button size="sm" variant="ghost" disabled={!enabled || busy || !rounds.length}
            className="min-h-11 text-muted-foreground hover:text-destructive" onClick={clear}>{t('clear')}</Button>
    </section>;
}

export function CreativeConfirm({ message, close, accept, trigger }: {
    message: string; close: () => void; accept: () => void; trigger: HTMLElement | null;
}) {
    const t = useTranslations('modelAudit.pelican');
    return <Dialog open onOpenChange={o=>{ if (!o) close(); }}>
        <DialogContent className="flex max-h-[90dvh] flex-col overflow-y-auto pb-[max(1rem,env(safe-area-inset-bottom))]"
            onCloseAutoFocus={e=>{e.preventDefault(); (trigger?.isConnected ? trigger : document.getElementById('creative-round-title'))?.focus();}}>
            <DialogHeader><DialogTitle>{t('confirmTitle')}</DialogTitle><DialogDescription>{message}</DialogDescription></DialogHeader>
            <div className="flex flex-wrap justify-end gap-2">
                <Button autoFocus variant="outline" className="min-h-11 min-w-11" onClick={close}>{t('back')}</Button>
                <Button variant="destructive" className="min-h-11 min-w-11" onClick={accept}>{t('confirm')}</Button>
            </div>
        </DialogContent>
    </Dialog>;
}
