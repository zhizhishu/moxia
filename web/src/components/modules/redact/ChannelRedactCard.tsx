'use client';

/** 渠道脱敏卡：按渠道开关 + 每个渠道的检测器定制（空串 = 继承全局默认）。 */

import { useMemo, useState, type CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronRight, EyeOff } from 'lucide-react';
import { Region } from '@/components/ui/surface';
import { Switch } from '@/components/ui/switch';
import { Button } from '@/components/ui/button';
import { useSettingList, SettingKey } from '@/api/endpoints/setting';
import { useChannelList, useUpdateChannel } from '@/api/endpoints/channel';
import type { RedactStats } from '@/api/endpoints/redact';
import { cn } from '@/lib/utils';
import { toast } from '@/components/common/Toast';
import { resolveFlags } from './flags';
import { DetectorPicker } from './DetectorPicker';

/** 分段筛选的两组：已开启 / 未开启（顶替原来两个可折叠的组头）。 */
const GROUPS = ['active', 'inactive'] as const;
type RedactGroup = (typeof GROUPS)[number];

export function ChannelRedactCard({ stats }: { stats?: RedactStats }) {
    const t = useTranslations('redact');
    const { data: channels } = useChannelList();
    const { data: settings } = useSettingList();
    const updateChannel = useUpdateChannel();
    const [expanded, setExpanded] = useState<number | null>(null);
    // 展开行只在点开那一次播 0fr→1fr，播完撤掉 overflow-hidden（焦点环不被裁）。
    const [revealedRow, setRevealedRow] = useState(false);
    // 分组筛选（按名字/id 搜，再按「是否已开启脱敏」分段）：默认停在「未开启」——
    // 那正是旧折叠组头默认展开的那一组，默认看到的内容与改版前一致。
    const [query, setQuery] = useState('');
    const [group, setGroup] = useState<RedactGroup>('inactive');

    const valueOf = (key: string, fallback: string) =>
        settings?.find((s) => s.key === key)?.value ?? fallback;

    const masterEnabled = valueOf(SettingKey.RedactEnabled, 'false') === 'true';
    const globalDefaultFlags = resolveFlags(valueOf(SettingKey.RedactDefaultFlags, 'HPSIBEG'));

    // 复用现有渠道 mutation 钩子：失败提示由钩子统一走 getApiErrorMessage，调用点只补成功反馈。
    const patchChannel = (payload: { id: number; redact_enabled?: boolean; redact_flags?: string }) =>
        updateChannel.mutate(payload, {
            onSuccess: () => toast.success(t('toast.saved')),
        });

    const sorted = useMemo(() => {
        if (!channels) return [];
        return [...channels].sort((a, b) => {
            const diff = Number(b.raw.redact_enabled) - Number(a.raw.redact_enabled);
            if (diff !== 0) return diff;
            return a.raw.id - b.raw.id;
        });
    }, [channels]);

    // 搜索：名字包含关键字，或纯数字按 id 精确匹配；只做包含匹配、不引入模糊打分——脱敏是安全开关，搜出来什么必须可预期。
    const filtered = useMemo(() => {
        const q = query.trim().toLowerCase();
        if (!q) return sorted;
        return sorted.filter(({ raw }) => {
            if (raw.name.toLowerCase().includes(q)) return true;
            return /^\d+$/.test(q) && String(raw.id) === q;
        });
    }, [sorted, query]);

    const grouped = useMemo(() => ({
        active: filtered.filter(({ raw }) => raw.redact_enabled),
        inactive: filtered.filter(({ raw }) => !raw.redact_enabled),
    }), [filtered]);

    // 每渠道真实统计按 channel_id 对齐；渠道列表与统计都来自 {channel_id} 的同一份渠道表。
    const statsByChannel = useMemo(
        () => new Map((stats?.channels ?? []).map((entry) => [entry.channel_id, entry])),
        [stats],
    );

    const searching = query.trim() !== '';
    // 选中的组空、另一组有渠道时（例如渠道全已开启）跟随显示有内容的那一组：
    // 「没有匹配的渠道」只应出现在真的搜不到结果时；用户的选择仍留在 group 里。
    const other: RedactGroup = group === 'active' ? 'inactive' : 'active';
    const shownGroup: RedactGroup = !searching && grouped[group].length === 0 && grouped[other].length > 0 ? other : group;
    // 搜索时两段都显示（旧行为也是全展开）：搜到的东西不能因为停在某个分组而消失。
    const visibleGroups: RedactGroup[] = searching ? [...GROUPS] : [shownGroup];
    const visibleCount = visibleGroups.reduce((total, key) => total + grouped[key].length, 0);

    const toggleRow = (id: number) => {
        setExpanded((current) => (current === id ? null : id));
        setRevealedRow(true);
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-3">
                <div className="flex min-w-0 items-center gap-3">
                    <EyeOff className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                    <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('channel.title')}</h2>
                </div>
                {sorted.length > 0 ? (
                    <div
                        role="tablist"
                        aria-label={t('channel.title')}
                        data-slot="seg-glide"
                        style={{ '--seg-n': GROUPS.length, '--seg-i': GROUPS.indexOf(shownGroup), '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
                        className="inline-grid max-w-full min-w-0 grid-flow-col auto-cols-fr items-center rounded-xl bg-muted p-0.5"
                    >
                        <span aria-hidden="true" data-seg-pill="" />
                        {GROUPS.map((key) => (
                            <button
                                key={key}
                                type="button"
                                role="tab"
                                aria-selected={shownGroup === key}
                                disabled={searching}
                                onClick={() => setGroup(key)}
                                className={cn(
                                    'min-w-0 truncate whitespace-nowrap rounded-[10px] px-3 py-1.5 text-sm font-medium transition-colors max-md:min-h-11 disabled:cursor-not-allowed disabled:opacity-60',
                                    shownGroup === key ? 'text-foreground' : 'text-muted-foreground hover:text-foreground',
                                )}
                            >
                                {key === 'active'
                                    ? t('channel.groupActive', { count: grouped.active.length })
                                    : t('channel.groupInactive', { count: grouped.inactive.length })}
                            </button>
                        ))}
                    </div>
                ) : null}
            </div>

            <div className="mt-4">
                <input
                    type="text"
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                    placeholder={t('channel.searchPlaceholder')}
                    className="h-9 w-full rounded-lg border border-input bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none"
                />
                {searching ? (
                    <p className="mt-2 text-xs leading-5 text-muted-foreground">{t('channel.searchResult', { count: filtered.length })}</p>
                ) : null}
            </div>

            <div className="mt-4 space-y-2">
                {sorted.length === 0 ? (
                    <p className="py-6 text-center text-sm text-muted-foreground">{t('channel.empty')}</p>
                ) : null}
                {sorted.length > 0 && visibleCount === 0 ? (
                    <p className="py-6 text-center text-sm text-muted-foreground">{t('channel.searchEmpty')}</p>
                ) : null}
                {visibleGroups.map((key) => {
                    const items = grouped[key];
                    if (items.length === 0) return null;
                    return (
                        <div key={key} data-slot="reveal-rows" className="min-w-0 space-y-2">
                            {items.map(({ raw }, index) => {
                                // 后端把空串当“继承全局”；剔除两端空白再判，不能因为多了一个空格就当自定义。
                                const channelFlags = (raw.redact_flags ?? '').trim();
                                // 空串 = 继承全局默认 (后端语义), 非空 = 该渠道自定义
                                const inherits = channelFlags === '';
                                // 实际生效 = 渠道自定义值, 否则全局默认值；空串再往上翻成“全部检测器”。
                                const effectiveFlags = resolveFlags(inherits ? globalDefaultFlags : channelFlags);
                                const effectiveLabel = effectiveFlags;
                                // 三态徽章 (+ 总闸态): 未启用 / 总闸关闭 / 继承默认 / 自定义
                                const badge = !raw.redact_enabled
                                    ? { text: t('channel.statusDisabled'), cls: 'bg-muted text-muted-foreground' }
                                    : !masterEnabled
                                      ? { text: t('channel.statusMasterDisabled'), cls: 'bg-amber-500/10 text-amber-600 dark:text-amber-400' }
                                      : inherits
                                        ? { text: t('channel.statusInherited', { flags: effectiveLabel }),
                                              cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' }
                                        : { text: t('channel.statusCustom'), cls: 'bg-sky-500/10 text-sky-600 dark:text-sky-400' };
                                const dotCls = !raw.redact_enabled ? 'bg-muted-foreground/30' : !masterEnabled ? 'bg-amber-500' : 'bg-emerald-500';
                                const open = expanded === raw.id;
                                const channelStats = statsByChannel.get(raw.id);
                                return (
                                    <Region
                                        key={raw.id}
                                        style={{ animationDelay: `${Math.min(index, 8) * 30}ms` }}
                                        className="animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] p-0! motion-reduce:animate-none"
                                    >
                                        {/* 手机：名称 + 三态徽章 + 开关排在同一条水平线上（名称 truncate、徽章封顶宽度），不再上下两行错位。 */}
                                        <div className="flex min-w-0 items-center gap-2 px-4 py-2">
                                            <button
                                                type="button"
                                                aria-expanded={open}
                                                onClick={() => toggleRow(raw.id)}
                                                className="flex min-h-11 min-w-0 flex-1 items-center gap-2 text-left md:min-h-9"
                                            >
                                                <span className={cn('h-2 w-2 shrink-0 rounded-full', dotCls)} />
                                                <span className="min-w-0 truncate text-sm font-medium text-foreground" title={raw.name}>
                                                    {raw.name}
                                                </span>
                                                <span className="shrink-0 text-xs tabular-nums text-muted-foreground">#{raw.id}</span>
                                                <ChevronRight
                                                    className={cn(
                                                        'size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none',
                                                        open ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                                                    )}
                                                    aria-hidden="true"
                                                />
                                            </button>
                                            <div className="flex shrink-0 items-center gap-2">
                                                {channelStats && channelStats.hits > 0 ? (
                                                    <span
                                                        className="shrink-0 text-xs font-medium tabular-nums text-primary"
                                                        title={t('audit.channelHits', { hits: channelStats.hits, scans: channelStats.scans })}
                                                    >
                                                        {channelStats.hits}
                                                    </span>
                                                ) : null}
                                                <span className={cn(
                                                    'max-w-20 shrink-0 truncate rounded-full px-2 py-0.5 text-[10px] font-medium sm:max-w-none',
                                                    badge.cls
                                                )}>
                                                    {badge.text}
                                                </span>
                                                <Switch
                                                    checked={raw.redact_enabled}
                                                    onCheckedChange={(v) => patchChannel({ id: raw.id, redact_enabled: v })}
                                                    disabled={updateChannel.isPending}
                                                />
                                            </div>
                                        </div>
                                        {open ? (
                                            <div
                                                onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealedRow(false); }}
                                                className={cn('grid min-w-0 grid-rows-[1fr]', revealedRow && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                                            >
                                                <div className={cn('min-h-0 min-w-0', revealedRow && 'overflow-hidden')}>
                                                    <div className="px-4 pt-2 pb-4">
                                                        <p className="mb-3 flex min-w-0 flex-wrap gap-x-4 gap-y-1 text-xs leading-5 text-muted-foreground">
                                                            <span>
                                                                {t('audit.channelHits', { hits: channelStats?.hits ?? 0, scans: channelStats?.scans ?? 0 })}
                                                            </span>
                                                            <span>
                                                                {channelStats && channelStats.last_hit_at > 0
                                                                    ? t('audit.channelLastHit', { time: new Date(channelStats.last_hit_at * 1000).toLocaleString() })
                                                                    : t('audit.channelNoHit')}
                                                            </span>
                                                        </p>
                                                        <DetectorPicker
                                                            flags={effectiveFlags}
                                                            scope="channel"
                                                            inherited={inherits}
                                                            disabled={updateChannel.isPending}
                                                            onChange={(next) => patchChannel({ id: raw.id, redact_flags: next })}
                                                        />
                                                        <p className="mt-2 text-xs leading-5 text-muted-foreground">
                                                            {t('channel.effective', { flags: effectiveLabel })}
                                                        </p>
                                                        {!inherits ? (
                                                            <div className="mt-2 flex flex-wrap items-center gap-2">
                                                                <Button
                                                                    type="button"
                                                                    variant="outline"
                                                                    size="sm"
                                                                    onClick={() => patchChannel({ id: raw.id, redact_flags: '' })}
                                                                    disabled={updateChannel.isPending}
                                                                >
                                                                    {t('channel.restoreInherit')}
                                                                </Button>
                                                            </div>
                                                        ) : null}
                                                    </div>
                                                </div>
                                            </div>
                                        ) : null}
                                    </Region>
                                );
                            })}
                        </div>
                    );
                })}
            </div>
        </div>
    );
}
