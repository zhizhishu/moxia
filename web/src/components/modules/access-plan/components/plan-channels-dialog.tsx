'use client';

import { useMemo, useState } from 'react';
import { Loader2, Save, Users } from 'lucide-react';
import { type AccessPlan, useUpdateAccessPlanMemberChannels } from '@/api/endpoints/access-plan';
import { toast } from '@/components/common/Toast';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { cn } from '@/lib/utils';
import { apiErrorMessage } from '../helpers';
import {
    buildPlanChannelRows,
    derivePlanChannelSelection,
    enabledChannelIds,
    sortedMemberChannelIds,
    toggleAllEnabledChannels,
    type PlanChannelOption,
} from '../plan-channels-helpers';
import { accessPlanText } from '../text';
import type { ChannelModelMapping, RouteChannelModel } from '../types';

/**
 * 逐档勾选成员渠道：方案只在这些渠道里挑路。
 * 列表顺序 = 启用未加入 → 启用已加入 → 停用（沉底，勾选保留但不参与选路）。
 */
export function PlanChannelsDialog({
    plan,
    channels,
    channelModels,
    channelMappings,
}: {
    plan: AccessPlan;
    channels: PlanChannelOption[];
    channelModels: RouteChannelModel[];
    channelMappings: ChannelModelMapping[];
}) {
    const t = accessPlanText;
    const updateMembers = useUpdateAccessPlanMemberChannels();
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const [selectedIds, setSelectedIds] = useState<Set<number>>(() => new Set(plan.member_channel_ids ?? []));
    const [legacyPreselected, setLegacyPreselected] = useState(false);

    // 触发器上的琥珀数字只在列表本身的事实上算：启用中、还没加入的渠道有几个。
    const unassignedCount = useMemo(
        () => derivePlanChannelSelection(plan, channels).unassignedEnabledChannels.length,
        [plan, channels],
    );
    const rows = useMemo(
        () => buildPlanChannelRows({ channels, selectedIds, channelModels, channelMappings, query }),
        [channels, selectedIds, channelModels, channelMappings, query],
    );
    const enabledIds = useMemo(() => enabledChannelIds(channels), [channels]);
    const enabledSelected = enabledIds.filter((id) => selectedIds.has(id));
    const allEnabledSelected = enabledIds.length > 0 && enabledSelected.length === enabledIds.length;
    const someEnabledSelected = enabledSelected.length > 0 && !allEnabledSelected;
    const disabledSelected = channels.some((channel) => channel.enabled === false && selectedIds.has(channel.id));

    // 打开那一刻才定基线：列表回刷不会改到用户正在改的勾选。
    const openEditor = () => {
        const selection = derivePlanChannelSelection(plan, channels);
        setSelectedIds(new Set(selection.initialSelectedIds));
        setLegacyPreselected(selection.isLegacyEmptyMembers);
        setQuery('');
        setOpen(true);
    };
    const onOpenChange = (next: boolean) => {
        if (next) {
            openEditor();
            return;
        }
        setOpen(false);
    };
    const toggle = (channelId: number, checked: boolean) => {
        setSelectedIds((current) => {
            const next = new Set(current);
            if (checked) next.add(channelId);
            else next.delete(channelId);
            return next;
        });
    };
    const save = () => {
        updateMembers.mutate(
            { access_plan_id: plan.id, channel_ids: sortedMemberChannelIds(selectedIds) },
            {
                onSuccess: () => {
                    setOpen(false);
                    toast.success(t('channels.saved'));
                },
                onError: (error) => {
                    toast.error(t('channels.saveFailed'), { description: apiErrorMessage(error) });
                },
            },
        );
    };

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <DialogTrigger asChild>
                <Button type="button" variant="outline" className="rounded-xl" title={unassignedCount > 0 ? t('channels.unassignedHint') : undefined}>
                    <Users className="size-4" />
                    <span className="min-w-0 truncate">{t('channels.trigger')}</span>
                    {unassignedCount > 0 ? (
                        <Badge variant="secondary" className="rounded-full bg-amber-500/15 text-amber-700 dark:text-amber-300">
                            {t('channels.unassigned', { count: unassignedCount })}
                        </Badge>
                    ) : null}
                </Button>
            </DialogTrigger>
            <DialogContent className="w-[calc(100vw-1rem)] max-w-full overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-w-2xl">
                <DialogHeader className="border-b border-border px-4 py-4 pr-12 sm:px-5">
                    <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2">
                        <Users className="size-5" />
                        <span className="min-w-0 truncate">{t('channels.title')}</span>
                        <Badge variant="outline" className="rounded-full">
                            {t('channels.selected', { count: selectedIds.size })}
                        </Badge>
                    </DialogTitle>
                    <DialogDescription>{t('channels.description')}</DialogDescription>
                </DialogHeader>

                <div className="grid max-h-[calc(100dvh-14rem)] min-w-0 gap-3 overflow-y-auto px-4 py-4 sm:px-5">
                    <Input
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                        aria-label={t('channels.searchPlaceholder')}
                        placeholder={t('channels.searchPlaceholder')}
                        className="min-w-0 rounded-xl"
                    />
                    {legacyPreselected ? (
                        <p className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs leading-5 text-amber-700 dark:text-amber-200">
                            {t('channels.legacyHint')}
                        </p>
                    ) : null}
                    <label className="flex cursor-pointer items-center gap-2 rounded-xl border border-border/70 bg-muted/20 px-3 py-2 text-xs">
                        <input
                            type="checkbox"
                            className="size-4 shrink-0 accent-primary"
                            checked={allEnabledSelected}
                            ref={(node) => { if (node) node.indeterminate = someEnabledSelected; }}
                            onChange={(event) => setSelectedIds((current) => toggleAllEnabledChannels(channels, current, event.target.checked))}
                        />
                        <span className="min-w-0 flex-1 break-words">{t('channels.selectAllEnabled')}</span>
                    </label>
                    {disabledSelected ? <p className="text-xs text-muted-foreground">{t('channels.disabledHint')}</p> : null}

                    <div className="grid min-w-0 gap-2">
                        {rows.length === 0 ? (
                            <p className="px-1 py-6 text-center text-sm text-muted-foreground">
                                {channels.length === 0 ? t('channels.empty') : t('channels.searchEmpty')}
                            </p>
                        ) : null}
                        {rows.map((row) => (
                            <label
                                key={row.id}
                                className={cn(
                                    'flex min-w-0 cursor-pointer items-start gap-2 rounded-xl border px-3 py-2 text-xs',
                                    row.selected ? 'border-primary/40 bg-primary/5' : 'border-border/60',
                                    !row.enabled && 'opacity-60',
                                )}
                            >
                                <input
                                    type="checkbox"
                                    className="mt-0.5 size-4 shrink-0 accent-primary"
                                    checked={row.selected}
                                    onChange={(event) => toggle(row.id, event.target.checked)}
                                />
                                <span className="grid min-w-0 flex-1 gap-0.5">
                                    <span className="flex min-w-0 flex-wrap items-center gap-1.5">
                                        <span className="shrink-0 font-mono text-[11px] text-muted-foreground">#{row.id}</span>
                                        <span className="min-w-0 break-words text-sm font-medium">{row.name}</span>
                                        <span className="shrink-0 text-[11px] text-muted-foreground">
                                            {t(row.enabled ? 'status.enabled' : 'status.disabled')}
                                        </span>
                                        {row.enabled && !row.selected ? (
                                            <Badge variant="secondary" className="shrink-0 rounded-full bg-amber-500/15 px-1.5 py-0 text-[10px] text-amber-700 dark:text-amber-300">
                                                {t('channels.rowUnjoined')}
                                            </Badge>
                                        ) : null}
                                    </span>
                                    <span className="flex min-w-0 flex-wrap items-center gap-1 text-[11px] text-muted-foreground">
                                        <span className="shrink-0">
                                            {row.modelCount > 0 ? t('channels.modelCount', { count: row.modelCount }) : t('channels.noModels')}
                                        </span>
                                        {row.modelNames.length > 0 ? (
                                            <span className="min-w-0 break-all font-mono">
                                                {row.modelNames.join(' · ')}
                                                {row.modelCount > row.modelNames.length
                                                    ? ` ${t('channels.modelMore', { count: row.modelCount - row.modelNames.length })}`
                                                    : ''}
                                            </span>
                                        ) : null}
                                    </span>
                                </span>
                            </label>
                        ))}
                    </div>
                </div>

                <DialogFooter className="flex-col gap-2 border-t border-border px-4 py-3 sm:px-5">
                    <DialogClose asChild>
                        <Button type="button" variant="outline" className="rounded-xl">
                            <span className="min-w-0 truncate">{t('actions.cancel')}</span>
                        </Button>
                    </DialogClose>
                    <Button type="button" className="rounded-xl" disabled={updateMembers.isPending} onClick={save}>
                        {updateMembers.isPending ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        <span className="min-w-0 truncate">{t('channels.save')}</span>
                    </Button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
