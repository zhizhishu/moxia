import { ChevronLeft, ChevronRight, Clock, Cpu, DollarSign, KeyRound, Percent, Zap } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { MonoSafeText } from '@/components/common/SafeText';
import { formatCacheRate, formatDuration, formatFirstToken, formatTime, maskSensitive } from './format';
import type { CardTranslations, LogPresentation } from './presentation';

export function DetailNavigation({ onNavigate, canNavigatePrev, canNavigateNext, mobile = false }: {
    onNavigate?: (direction: -1 | 1) => void;
    canNavigatePrev: boolean;
    canNavigateNext: boolean;
    mobile?: boolean;
}) {
    if (!onNavigate) return null;
    const className = mobile
        ? 'grid size-11 place-items-center rounded-lg text-muted-foreground transition-colors hover:text-foreground disabled:pointer-events-none disabled:opacity-30'
        : 'grid size-8 place-items-center rounded-lg border border-border bg-background text-muted-foreground transition-colors hover:text-foreground disabled:pointer-events-none disabled:opacity-30 max-md:size-11';
    return (
        <>
            <button type="button" onClick={() => onNavigate(-1)} disabled={!canNavigatePrev} aria-label="上一条（更新）"
                title={mobile ? undefined : '上一条（← 键）'} className={className}>
                <ChevronLeft className={mobile ? 'size-5' : 'size-4'} />
            </button>
            <button type="button" onClick={() => onNavigate(1)} disabled={!canNavigateNext} aria-label="下一条（更旧）"
                title={mobile ? undefined : '下一条（→ 键）'} className={className}>
                <ChevronRight className={mobile ? 'size-5' : 'size-4'} />
            </button>
        </>
    );
}

export function renderDetailFooter(log: RelayLog, p: LogPresentation, sensitiveVisible: boolean, t: CardTranslations) {
    return (
        <>
            <div className="flex items-center gap-2"><Clock className="size-3.5 text-muted-foreground" /><span className="tabular-nums">{formatTime(log.time)}</span></div>
            {p.requestAPIKeyName && <div className="flex min-w-0 items-center gap-2"><KeyRound className="size-3.5 shrink-0 text-muted-foreground" /><MonoSafeText value={maskSensitive(p.requestAPIKeyName, sensitiveVisible)} className="text-muted-foreground" /></div>}
            <div className="flex items-center gap-2"><Zap className="size-3.5 text-muted-foreground" /><span className="min-w-0 break-words">{t('firstTokenTime')}: {formatFirstToken(log.ftut)}</span></div>
            <div className="flex items-center gap-2"><Cpu className="size-3.5 text-muted-foreground" /><span className="min-w-0 break-words">{t('totalTime')}: {formatDuration(log.use_time)}</span></div>
            {!p.isModelTest && (
                <div className="flex items-center gap-2"><Percent className="size-3.5 text-muted-foreground" /><span className="min-w-0 break-words">
                    {t('cacheHit')}: {(log.cache_hit_tokens ?? 0).toLocaleString()} / {formatCacheRate(log.cache_hit_rate)}
                    {(log.cache_write_tokens ?? 0) > 0 && ` · ${t('cacheWrite')}: ${log.cache_write_tokens.toLocaleString()}`}
                    {(log.cache_input_tokens ?? 0) > 0 && ` · ${t('cacheInput')}: ${log.cache_input_tokens.toLocaleString()}`}
                </span></div>
            )}
            {!p.isModelTest && <div className="flex items-center gap-2"><DollarSign className="size-3.5 text-emerald-500" /><span className="whitespace-nowrap font-medium tabular-nums text-emerald-600 dark:text-emerald-400">{t('cost')}: {Number(log.cost).toFixed(6)}</span></div>}
        </>
    );
}
