import { useState, type CSSProperties } from 'react';
import { ChevronDown } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { MCPStats, MCPUsage } from '@/api/endpoints/mcp';
import { sharePercent } from './breakdown-share';
import { card, clientName, money, type ActivityTime } from './mcp-format';

const BREAKDOWN_TABS = ['byUser', 'byChannel'] as const;
type BreakdownTab = (typeof BREAKDOWN_TABS)[number];

function Metrics({ row }: { row: MCPUsage }) {
    const t = useTranslations('mcp');
    return <span className="flex min-w-0 flex-wrap items-baseline gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums lg:justify-end">
        <span>{t('calls')} {row.calls}</span>
        <span>{t('images')} {row.images}</span>
        <span className="font-medium text-foreground">{money(row.cost)}</span>
        <span className={row.failed ? 'text-destructive' : undefined}>{t('failed')} {row.failed}</span>
    </span>;
}

function Share({ cost, totalCost }: { cost: number; totalCost: number }) {
    const t = useTranslations('mcp');
    const percent = sharePercent(cost, totalCost);
    const label = percent > 0 && percent < 0.1 ? '<0.1%' : `${Number(percent.toFixed(1))}%`;
    return <span title={t('share')} className="flex w-full min-w-0 items-center gap-2 text-xs text-muted-foreground tabular-nums lg:w-32">
        <span className="sr-only">{t('share')}</span>
        <span className="h-1 flex-1 overflow-hidden rounded-full bg-muted">
            <span className="block h-full rounded-full bg-primary transition-[width] duration-300 motion-reduce:transition-none" style={{ width: `${percent}%` }} />
        </span>
        <span className="w-12 text-right">{label}</span>
    </span>;
}

type Props = {
    data: MCPStats;
    isAdmin: boolean;
    time: ActivityTime;
    openLogs: (userId?: number) => void;
};

export function Breakdown({ data, isAdmin, time, openLogs }: Props) {
    const t = useTranslations('mcp');
    const [tab, setTab] = useState<BreakdownTab>('byUser');
    const [expanded, setExpanded] = useState<number>();
    const rows = !isAdmin ? data.top_keys : tab === 'byUser' ? data.top_users : data.top_channels;
    if (!isAdmin && !rows.length) return null;

    return <section className={card}>
        {isAdmin ? <div role="tablist" aria-label={t('usage')} data-slot="seg-glide"
            style={{ '--seg-n': BREAKDOWN_TABS.length, '--seg-i': BREAKDOWN_TABS.indexOf(tab), '--seg-radius': '0.5rem' } as CSSProperties}
            className="grid w-full grid-cols-2 rounded-xl bg-muted p-1 md:w-72">
            <span aria-hidden="true" data-seg-pill="" />
            {BREAKDOWN_TABS.map(id => <button key={id} type="button" role="tab" aria-selected={id === tab}
                onClick={() => setTab(id)}
                className={`min-h-11 rounded-lg px-3 text-sm font-medium transition-colors md:min-h-8 ${id === tab ? 'text-foreground' : 'text-muted-foreground'}`}>
                {id === 'byUser' ? t('tabs.byUser') : t('tabs.byChannel')}
            </button>)}
        </div> : <h2 className="text-lg font-semibold">{t('byKey')}</h2>}
        <ul role={isAdmin ? 'tabpanel' : undefined} aria-label={isAdmin ? t(`tabs.${tab}`) : undefined} className="min-w-0 space-y-4">
            {!rows.length && <li className="text-sm text-muted-foreground">{t('empty')}</li>}
            {rows.map(row => {
                const user = 'user_id' in row ? row : undefined;
                const id = 'user_id' in row ? row.user_id : 'channel_id' in row ? row.channel_id : row.api_key_id;
                const open = !!user && expanded === user.user_id;
                const keyName = user?.last_api_key_name || (user?.last_api_key_id ? `Key #${user.last_api_key_id}` : '');
                const meta = [keyName, 'last_client' in row ? clientName(row.last_client) : ''].filter(Boolean).join(' · ');
                const content = <>
                    <span className="min-w-0 flex-1">
                        <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                            <span className="truncate text-sm font-medium" title={row.name}>{row.name || `#${id}`}</span>
                            {'last_used_at' in row && time(row.last_used_at)}
                            {user && <ChevronDown aria-hidden className={`size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none ${open ? 'rotate-180' : ''}`} />}
                        </span>
                        {meta && <span className="mt-1 block truncate text-xs text-muted-foreground" title={meta}>{meta}</span>}
                    </span>
                    <Metrics row={row} />
                    <Share cost={row.cost} totalCost={data.totals.cost} />
                </>;
                const layout = 'flex w-full min-w-0 flex-col gap-2 py-1 text-left lg:flex-row lg:items-center lg:gap-6';
                return <li key={`${tab}-${id}`} className="group min-w-0">
                    {user ? <>
                        <div className="flex min-w-0 flex-wrap items-center gap-x-4">
                            <button type="button" aria-expanded={open} onClick={() => setExpanded(open ? undefined : user.user_id)}
                                className={`${layout} min-h-11 rounded-lg hover:bg-muted/40 lg:flex-1`}>{content}</button>
                            {user.user_id > 0 && <button type="button" onClick={() => openLogs(user.user_id)}
                                className="ml-auto min-h-11 shrink-0 text-sm font-medium text-primary transition-opacity pointer-fine:lg:opacity-0 group-hover:opacity-100 focus-visible:opacity-100 motion-reduce:transition-none">
                                {t('viewUserLogs')}
                            </button>}
                        </div>
                        <div inert={!open} className={`grid transition-[grid-template-rows] duration-300 ease-enter motion-reduce:transition-none ${open ? 'grid-rows-[1fr]' : 'grid-rows-[0fr]'}`}>
                            <ul className="min-h-0 overflow-hidden">
                                {user.tools.map(tool => <li key={tool.tool} className="flex min-w-0 flex-wrap items-center justify-between gap-2 py-2 md:px-4">
                                    <code className="break-all text-xs">{tool.tool}</code>
                                    <Metrics row={tool} />
                                </li>)}
                            </ul>
                        </div>
                    </> : <div className={layout}>{content}</div>}
                </li>;
            })}
        </ul>
    </section>;
}
