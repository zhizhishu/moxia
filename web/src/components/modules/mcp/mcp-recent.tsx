import { useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronDown } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import type { MCPFailureGroup } from '@/api/endpoints/mcp';
import { classifyRelayLogSeverity } from '@/api/endpoints/log-severity';
import { LogCard } from '../log/Item';
import { formatDuration } from '../log/item/format';
import { card, money, toolName, type ActivityTime } from './mcp-format';

export function Failures({ failures, time }: { failures: MCPFailureGroup[]; time: ActivityTime }) {
    const t = useTranslations('mcp');
    const [expanded, setExpanded] = useState<number>();
    if (failures.length === 0) return null;

    return <section className={card}>
        <h2 className="text-lg font-semibold">{t('failures')}</h2>
        <ul>
            {failures.map(group => {
                const open = expanded === group.sample_log_id;
                const summary = group.error === '[redacted]' ? t('callFailed') : group.error;
                return <li key={group.sample_log_id} className="min-w-0">
                    <button type="button" aria-expanded={open} onClick={() => setExpanded(open ? undefined : group.sample_log_id)}
                        className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-lg text-left text-sm hover:bg-muted/40">
                        <code className="max-w-[40%] truncate text-xs" title={group.tool}>{group.tool}</code>
                        <span className="min-w-0 flex-1 truncate text-muted-foreground">{summary}</span>
                        <span className="shrink-0 text-destructive tabular-nums">×{group.count}</span>
                        <ChevronDown aria-hidden className={`size-4 shrink-0 transition-transform motion-reduce:transition-none ${open ? 'rotate-180' : ''}`} />
                    </button>
                    <div inert={!open} className={`grid transition-[grid-template-rows] duration-300 ease-enter motion-reduce:transition-none ${open ? 'grid-rows-[1fr]' : 'grid-rows-[0fr]'}`}>
                        <div className="min-h-0 overflow-hidden">
                            <p className="break-words text-sm [overflow-wrap:anywhere]">{summary}</p>
                            <p className="mt-2 pb-4 text-xs text-muted-foreground">{t('lastFailure')} {time(group.last_at)}</p>
                        </div>
                    </div>
                </li>;
            })}
        </ul>
    </section>;
}

type Props = {
    recent: RelayLog[];
    time: ActivityTime;
    isAdmin: boolean;
    openLogs: () => void;
};

export function Recent({ recent, isAdmin, time, openLogs }: Props) {
    const t = useTranslations('mcp');
    const status = useTranslations('log.card');
    const [detail, setDetail] = useState<RelayLog | null>(null);
    return <section className={card}>
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
            <h2 className="text-lg font-semibold">{t('recent')}</h2>
            <button type="button" onClick={() => openLogs()} className="min-h-11 text-sm font-medium text-primary">{t('viewAll')}</button>
        </div>
        <ul className="space-y-2">
            {recent.length === 0 && <li className="text-sm text-muted-foreground">{t('empty')}</li>}
            {recent.map(log => {
                const who = isAdmin ? [log.user_name || (log.user_id ? `#${log.user_id}` : ''),
                    log.request_api_key_name || (log.api_key_id ? `Key #${log.api_key_id}` : '')].filter(Boolean).join(' · ') : '';
                const route = [log.request_model_name, isAdmin && log.channel > 0 && log.channel_name].filter(Boolean).join(' · ');
                const severity = classifyRelayLogSeverity(log);
                const label = severity === 'error' ? 'failedStatus' : severity === 'warn' ? 'warnStatus' : 'successStatus';
                return <li key={log.id} className="min-w-0">
                    <button type="button" onClick={() => setDetail(log)} aria-haspopup="dialog"
                        className="flex min-h-11 w-full min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-2 rounded-lg py-2 text-left text-sm hover:bg-muted/40 lg:flex-nowrap">
                        <span className="flex w-full min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-1 lg:w-72">
                            <code className="min-w-0 truncate text-xs">{toolName(log)}</code>
                            {time(log.time)}
                        </span>
                        <span className="flex min-w-0 flex-1 basis-full flex-col gap-1 text-xs text-muted-foreground lg:basis-0">
                            {who && <span className="truncate text-foreground" title={who}>{who}</span>}
                            {route && <span className="truncate" title={route}>{route}</span>}
                        </span>
                        <span className="flex min-w-0 flex-wrap gap-x-4 gap-y-1 text-xs tabular-nums">
                            <span className="text-muted-foreground">{formatDuration(log.use_time)}</span>
                            <span className="lg:w-20 lg:text-right">{money(log.cost)}</span>
                            <span className={severity === 'error' ? 'text-destructive' : 'text-muted-foreground'}>{status(label)}</span>
                        </span>
                    </button>
                </li>;
            })}
        </ul>
        {detail && <LogCard log={detail} detailOnly detailOpen onDetailOpenChange={(_, open) => { if (!open) setDetail(null); }} />}
    </section>;
}
