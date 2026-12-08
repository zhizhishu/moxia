'use client';

import { useMemo, useState } from 'react';
import type { AccessPlanRouteTarget } from '@/api/endpoints/access-plan';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { scanRouteCandidates, type RouteDirectoryChannel } from '../json-editor-helpers';
import { accessPlanText } from '../text';

const candidateKey = (target: AccessPlanRouteTarget) => `${target.request_model.toLowerCase()}|${target.channel_id}`;

export function RouteJsonDirectory({ directory, targets, modelsReady, onMerge }: {
    directory: RouteDirectoryChannel[];
    targets: AccessPlanRouteTarget[];
    modelsReady: boolean;
    onMerge: (selected: AccessPlanRouteTarget[]) => boolean;
}) {
    const t = accessPlanText;
    const [query, setQuery] = useState('');
    const [scanned, setScanned] = useState(false);
    const [selected, setSelected] = useState<Set<string>>(new Set());
    const search = query.trim().toLowerCase();
    const channelMatches = (channel: RouteDirectoryChannel) => !search
        || channel.name.toLowerCase().includes(search)
        || (search.startsWith('#') ? String(channel.id) === search.slice(1) : String(channel.id).includes(search));
    const modelMatches = (model: { request_model: string; upstream_model: string }) => !search
        || `${model.request_model} ${model.upstream_model}`.toLowerCase().includes(search);
    const visibleChannels = directory.filter((channel) => channelMatches(channel) || channel.models.some(modelMatches));
    const candidates = useMemo(() => scanned ? scanRouteCandidates(directory, targets) : [], [scanned, directory, targets]);
    const selectedCandidates = candidates.filter((target) => selected.has(candidateKey(target)));
    const groups = directory.flatMap((channel) => {
        const rows = candidates.filter((target) => target.channel_id === channel.id && (channelMatches(channel) || modelMatches(target)));
        return rows.length ? [{ channel, rows }] : [];
    });
    const toggle = (keys: string[], checked: boolean) => setSelected((current) => {
        const next = new Set(current);
        keys.forEach((key) => { if (checked) next.add(key); else next.delete(key); });
        return next;
    });
    const copyId = async (id: number) => {
        try {
            await navigator.clipboard.writeText(String(id));
            toast.success(t('routes.jsonIdCopied', { id }));
        } catch {
            toast.error(t('routes.jsonCopyFailed'));
        }
    };

    return (
        <aside aria-label={t('routes.jsonDirectory')} className="grid min-w-0 content-start gap-4 rounded-xl border border-border/70 bg-background/40 p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="text-sm font-medium">{t('routes.jsonDirectory')}</h3>
                <Button type="button" variant="outline" size="sm" disabled={!modelsReady} onClick={() => { setScanned(true); setSelected(new Set()); }}>
                    {t('routes.jsonScan')}
                </Button>
            </div>
            <Input
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                aria-label={t('routes.jsonDirectorySearch')}
                placeholder={t('routes.jsonDirectorySearch')}
                className="min-w-0"
            />
            {!modelsReady && <p className="text-xs text-muted-foreground">{t('routes.jsonModelsUnavailable')}</p>}
            <div className="grid min-w-0 gap-2">
                {visibleChannels.length === 0 && <p className="text-xs text-muted-foreground">{t('routes.channelSearchEmpty')}</p>}
                {visibleChannels.map((channel) => (
                    <div key={channel.id} className="min-w-0 rounded-xl border border-border/60 px-2 py-2">
                        <div className="flex min-w-0 items-center gap-2">
                            <span className="shrink-0 font-mono text-xs">#{channel.id}</span>
                            <span className="min-w-0 flex-1 break-words text-xs font-medium">{channel.name}</span>
                            <span className={channel.enabled ? 'shrink-0 text-xs text-primary' : 'shrink-0 text-xs text-muted-foreground'}>
                                {t(channel.enabled ? 'status.enabled' : 'status.disabled')}
                            </span>
                            <Button type="button" variant="ghost" size="sm" aria-label={t('routes.jsonCopyChannelId', { id: channel.id })} onClick={() => void copyId(channel.id)}>
                                {t('routes.jsonCopyId')}
                            </Button>
                        </div>
                        <details className="min-w-0 text-xs text-muted-foreground">
                            <summary className="cursor-pointer py-1">{modelsReady ? t('routes.jsonModelCount', { count: channel.models.length }) : t('routes.jsonModelCountUnknown')}</summary>
                            <ul className="grid min-w-0 gap-1 pt-1">
                                {channel.models.filter((model) => channelMatches(channel) || modelMatches(model)).map((model) => (
                                    <li key={model.request_model} className="min-w-0 break-all font-mono">
                                        {model.request_model}{model.upstream_model !== model.request_model ? ` → ${model.upstream_model}` : ''}
                                    </li>
                                ))}
                            </ul>
                        </details>
                    </div>
                ))}
            </div>
            {scanned && (
                <section className="grid min-w-0 gap-2 border-t border-border/70 pt-4" aria-label={t('routes.jsonCandidates')}>
                    <h3 className="text-sm font-medium">{t('routes.jsonCandidates')}</h3>
                    <p className="text-xs text-muted-foreground">{t('routes.jsonCandidateHint')}</p>
                    {selectedCandidates.length > 0 && <p className="text-xs text-muted-foreground">{t('routes.jsonSelectedCount', { count: selectedCandidates.length })}</p>}
                    <Button
                        type="button"
                        variant="outline"
                        disabled={selectedCandidates.length === 0 || !modelsReady}
                        onClick={() => { if (onMerge(selectedCandidates)) setSelected(new Set()); }}
                    >
                        {t('routes.jsonMerge', { count: selectedCandidates.length })}
                    </Button>
                    {groups.length === 0 && <p className="text-xs text-muted-foreground">{t('routes.jsonCandidatesEmpty')}</p>}
                    {groups.map(({ channel, rows }) => (
                        <details key={channel.id} className="min-w-0 rounded-xl border border-border/60 p-2">
                            <summary className="cursor-pointer break-words text-xs font-medium">#{channel.id} {channel.name} · {t('routes.targetCount', { count: rows.length })}</summary>
                            <div className="grid min-w-0 gap-2 pt-2">
                                <label className="flex cursor-pointer items-center gap-2 py-1 text-xs">
                                    <input
                                        type="checkbox"
                                        className="size-4 accent-primary"
                                        checked={rows.every((target) => selected.has(candidateKey(target)))}
                                        ref={(node) => { if (node) node.indeterminate = rows.some((target) => selected.has(candidateKey(target))) && !rows.every((target) => selected.has(candidateKey(target))); }}
                                        onChange={(event) => toggle(rows.map(candidateKey), event.target.checked)}
                                    />
                                    {t('routes.jsonSelectChannel')}
                                </label>
                                {rows.map((target) => (
                                    <label key={candidateKey(target)} className="flex min-w-0 cursor-pointer items-start gap-2 py-1 text-xs">
                                        <input
                                            type="checkbox"
                                            className="size-4 shrink-0 accent-primary"
                                            checked={selected.has(candidateKey(target))}
                                            onChange={(event) => toggle([candidateKey(target)], event.target.checked)}
                                        />
                                        <span className="min-w-0 break-all font-mono">{target.request_model}{target.upstream_model !== target.request_model ? ` → ${target.upstream_model}` : ''}</span>
                                    </label>
                                ))}
                            </div>
                        </details>
                    ))}
                </section>
            )}
        </aside>
    );
}
