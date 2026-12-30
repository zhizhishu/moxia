import { ChevronLeft, ChevronRight, Clock, KeyRound } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { MonoSafeText } from '@/components/common/SafeText';
import { formatTime, maskSensitive } from './format';
import type { LogPresentation } from './presentation';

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

export function renderDetailFooter(log: RelayLog, p: LogPresentation, sensitiveVisible: boolean) {
    return (
        <>
            <div className="flex items-center gap-2"><Clock className="size-3.5 text-muted-foreground" /><span className="tabular-nums">{formatTime(log.time)}</span></div>
            {p.requestAPIKeyName && <div className="flex min-w-0 items-center gap-2"><KeyRound className="size-3.5 shrink-0 text-muted-foreground" /><MonoSafeText value={maskSensitive(p.requestAPIKeyName, sensitiveVisible)} className="text-muted-foreground" /></div>}
        </>
    );
}
