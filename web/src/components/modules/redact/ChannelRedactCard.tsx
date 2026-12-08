'use client';

/** 渠道脱敏卡：按渠道开关 + 每个渠道的检测器定制（空串 = 继承全局默认）。 */

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { EyeOff } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { useSettingList, SettingKey } from '@/api/endpoints/setting';
import { useChannelList, useUpdateChannel } from '@/api/endpoints/channel';
import { cn } from '@/lib/utils';
import { toast } from '@/components/common/Toast';
import { resolveFlags } from './flags';
import { DetectorPicker } from './DetectorPicker';

export function ChannelRedactCard() {
    const t = useTranslations('redact');
    const { data: channels } = useChannelList();
    const { data: settings } = useSettingList();
    const updateChannel = useUpdateChannel();
    const [expanded, setExpanded] = useState<number | null>(null);
    // 搜索与折叠（按名字/id 过滤；按“是否已开启脱敏”分组，默认收起已开启组）：渠道一多，满屏开关找不到要改的那个。
    const [query, setQuery] = useState('');
    const [collapsed, setCollapsed] = useState<{ active: boolean; inactive: boolean }>({
        active: true,
        inactive: false,
    });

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

    // 两组：已开启 / 未开启。搜索时全部展开, 否则用户搜到了却被折叠会以为没结果。
    const groups = useMemo(() => {
        const active = filtered.filter(({ raw }) => raw.redact_enabled);
        const inactive = filtered.filter(({ raw }) => !raw.redact_enabled);
        return [
            { key: 'active' as const, items: active },
            { key: 'inactive' as const, items: inactive },
        ];
    }, [filtered]);

    const searching = query.trim() !== '';

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex items-center gap-3">
                <EyeOff className="h-5 w-5 shrink-0 text-muted-foreground" />
                <div className="min-w-0">
                    <p className="text-sm font-semibold text-foreground">{t('channel.title')}</p>
                    <p className="mt-0.5 text-xs text-muted-foreground">{t('channel.subtitle')}</p>
                </div>
            </div>

            <div className="mt-4">
                <input
                    type="text"
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                    placeholder={t('channel.searchPlaceholder')}
                    className="h-9 w-full rounded-lg border border-border bg-background px-3 text-sm text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none"
                />
                {searching && (
                    <p className="mt-1.5 text-xs text-muted-foreground">{t('channel.searchResult', { count: filtered.length })}</p>
                )}
            </div>

            <div className="mt-5 space-y-2">
                {sorted.length === 0 && (
                    <p className="py-6 text-center text-sm text-muted-foreground">{t('channel.empty')}</p>
                )}
                {sorted.length > 0 && filtered.length === 0 && (
                    <p className="py-6 text-center text-sm text-muted-foreground">{t('channel.searchEmpty')}</p>
                )}
                {groups.map(({ key, items }) => {
                    if (items.length === 0) return null;
                    const isCollapsed = searching ? false : collapsed[key];
                    return (
                        <div key={key} className="space-y-2">
                            <button
                                type="button"
                                onClick={() => setCollapsed((prev) => ({ ...prev, [key]: !prev[key] }))}
                                disabled={searching}
                                className="flex w-full items-center gap-2 rounded-lg px-1 py-1 text-left text-xs font-medium text-muted-foreground hover:text-foreground disabled:cursor-default"
                            >
                                <span className={cn('transition-transform', isCollapsed ? '' : 'rotate-90')}>
                                    ▸
                                </span>
                                <span>
                                    {key === 'active'
                                        ? t('channel.groupActive', { count: items.length })
                                        : t('channel.groupInactive', { count: items.length })}
                                </span>
                            </button>
                            {!isCollapsed &&
                                items.map(({ raw }) => {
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
                                    return (
                                        <div key={raw.id} className="rounded-xl border border-border bg-background">
                                            {/* 手机：名称 + 三态徽章 + 开关排在同一条水平线上（名称 truncate、徽章封顶宽度），不再上下两行错位。 */}
                                            <div className="flex min-w-0 items-center gap-2 px-4 py-3">
                                                <button
                                                    type="button"
                                                    className="flex min-w-0 flex-1 items-center gap-2 text-left"
                                                    onClick={() => setExpanded(expanded === raw.id ? null : raw.id)}
                                                >
                                                    <span className={cn('h-2 w-2 shrink-0 rounded-full', dotCls)} />
                                                    <span className="min-w-0 truncate text-sm font-medium text-foreground" title={raw.name}>
                                                        {raw.name}
                                                    </span>
                                                    <span className="shrink-0 text-xs text-muted-foreground">#{raw.id}</span>
                                                </button>
                                                <div className="flex shrink-0 items-center gap-2">
                                                    <span className={cn(
                                                        'max-w-28 shrink-0 truncate rounded-full px-2 py-0.5 text-[10px] font-medium sm:max-w-none',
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
                                            {expanded === raw.id && (
                                                <div className="border-t border-border px-4 py-3">
                                                    <DetectorPicker
                                                        flags={effectiveFlags}
                                                        scope="channel"
                                                        inherited={inherits}
                                                        disabled={updateChannel.isPending}
                                                        onChange={(next) => patchChannel({ id: raw.id, redact_flags: next })}
                                                    />
                                                    <p className="mt-2 text-xs text-muted-foreground">{t('channel.flagsHint')}</p>
                                                    <p className="mt-2 text-xs text-muted-foreground">
                                                        {t('channel.effective', { flags: effectiveLabel })}
                                                    </p>
                                                    {inherits ? (
                                                        <p className="mt-1 text-xs text-muted-foreground">
                                                            {t('channel.inheritedNotice', { flags: effectiveLabel })}
                                                        </p>
                                                    ) : (
                                                        <div className="mt-1 flex flex-wrap items-center gap-2">
                                                            <p className="text-xs text-muted-foreground">
                                                                {t('channel.customNotice')}
                                                            </p>
                                                            <button
                                                                type="button"
                                                                data-compact="true"
                                                                onClick={() => patchChannel({ id: raw.id, redact_flags: '' })}
                                                                disabled={updateChannel.isPending}
                                                                className="h-7 rounded-md border border-dashed border-border px-2 text-xs text-muted-foreground hover:bg-muted/70"
                                                            >
                                                                {t('channel.restoreInherit')}
                                                            </button>
                                                        </div>
                                                    )}
                                                </div>
                                            )}
                                        </div>
                                    );
                                })}
                        </div>
                    );
                })}
            </div>
        </div>
    );
}
