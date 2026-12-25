'use client';

/** 渠道卡：每个渠道可定制的检测器规则（redact_flags，空串 = 继承全局默认）+ 按已保存范围算出的覆盖状态。
 *  渠道「开不开」不再由本卡决定：脱敏范围（方案 × 渠道矩阵）是唯一来源，这里只读不写 redact_enabled。 */

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronRight, EyeOff } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { useSettingList, SettingKey } from '@/api/endpoints/setting';
import { useChannelList, useUpdateChannel } from '@/api/endpoints/channel';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { useRedactScope, type RedactStats } from '@/api/endpoints/redact';
import { cn } from '@/lib/utils';
import { toast } from '@/components/common/Toast';
import { ALL_REDACT_FLAGS, resolveFlags } from './flags';
import { DetectorPicker } from './DetectorPicker';
import { channelScopeCoverage, type ChannelScopeCoverage } from './redact-scope';

/** 排序档：整渠道覆盖的排前面（最该看的先看到），未加载 / 未覆盖的沉底。 */
const COVERAGE_RANK: Record<ChannelScopeCoverage['kind'], number> = { all: 0, partial: 1, none: 2 };

/** 覆盖率徽章配色：总开关关着时一律琥珀——范围再对，当下也不会生效。 */
function coverageTone(kind: ChannelScopeCoverage['kind'] | null, masterEnabled: boolean) {
    if (!masterEnabled) return { chip: 'bg-amber-500/10 text-amber-600 dark:text-amber-400', dot: 'bg-amber-500' };
    if (kind === 'all') return { chip: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400', dot: 'bg-emerald-500' };
    if (kind === 'partial') return { chip: 'bg-amber-500/10 text-amber-600 dark:text-amber-400', dot: 'bg-amber-500' };
    return { chip: 'bg-muted text-muted-foreground', dot: 'bg-muted-foreground/30' };
}

export function ChannelRedactCard({ stats }: { stats?: RedactStats }) {
    const t = useTranslations('redact');
    const { data: channels } = useChannelList();
    const { data: settings } = useSettingList();
    const { data: planList } = useAccessPlanList();
    // 覆盖状态只看已保存的范围：草稿还没保存时不能说这个渠道已经脱敏了。
    const { data: savedScope } = useRedactScope();
    const updateChannel = useUpdateChannel();
    const [expanded, setExpanded] = useState<number | null>(null);
    // 展开行只在点开那一次播 0fr→1fr，播完撤掉 overflow-hidden（焦点环不被裁）。
    const [revealedRow, setRevealedRow] = useState(false);
    const [query, setQuery] = useState('');

    const valueOf = (key: string, fallback: string) =>
        settings?.find((s) => s.key === key)?.value ?? fallback;

    const masterEnabled = valueOf(SettingKey.RedactEnabled, 'false') === 'true';
    const globalDefaultFlags = resolveFlags(valueOf(SettingKey.RedactDefaultFlags, ALL_REDACT_FLAGS));
    const planIDs = useMemo(() => (planList ?? []).map((plan) => plan.id), [planList]);

    // 复用现有渠道 mutation 钩子：失败提示由钩子统一走 getApiErrorMessage，调用点只补成功反馈。
    const patchChannel = (payload: { id: number; expected_revision: number; redact_flags: string }) =>
        updateChannel.mutate(payload, {
            onSuccess: () => toast.success(t('toast.saved')),
        });

    const coverageByChannel = useMemo(() => {
        const map = new Map<number, ChannelScopeCoverage>();
        // 方案表没到之前 planIDs 是空的，分母会临时变成 1（整渠道包含会冒充「全部生效」）：
        // 宁可先显示中性的「—」，也不拿半个分母下结论。
        if (!savedScope || !channels || !planList) return map;
        for (const { raw } of channels) map.set(raw.id, channelScopeCoverage(savedScope, raw.id, planIDs));
        return map;
    }, [savedScope, channels, planList, planIDs]);

    // 排序：覆盖得越多越靠前，同档按 id；范围还没加载时一律沉底，不按旧版渠道开关猜。
    const sorted = useMemo(() => {
        if (!channels) return [];
        const rankOf = (id: number) => {
            const coverage = coverageByChannel.get(id);
            return coverage ? COVERAGE_RANK[coverage.kind] : 3;
        };
        return [...channels].sort((a, b) => rankOf(a.raw.id) - rankOf(b.raw.id) || a.raw.id - b.raw.id);
    }, [channels, coverageByChannel]);

    // 搜索：名字包含关键字，或纯数字按 id 精确匹配；只做包含匹配、不引入模糊打分——脱敏是安全开关，搜出来什么必须可预期。
    const filtered = useMemo(() => {
        const q = query.trim().toLowerCase();
        if (!q) return sorted;
        return sorted.filter(({ raw }) => {
            if (raw.name.toLowerCase().includes(q)) return true;
            return /^\d+$/.test(q) && String(raw.id) === q;
        });
    }, [sorted, query]);

    // 每渠道真实统计按 channel_id 对齐；渠道列表与统计都来自 {channel_id} 的同一份渠道表。
    const statsByChannel = useMemo(
        () => new Map((stats?.channels ?? []).map((entry) => [entry.channel_id, entry])),
        [stats],
    );

    const searching = query.trim() !== '';

    const toggleRow = (id: number) => {
        setExpanded((current) => (current === id ? null : id));
        setRevealedRow(true);
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6">
            <div className="flex min-w-0 items-center gap-3">
                <EyeOff className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('channel.rulesTitle')}</h2>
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
                {sorted.length > 0 && filtered.length === 0 ? (
                    <p className="py-6 text-center text-sm text-muted-foreground">{t('channel.searchEmpty')}</p>
                ) : null}
                <div data-slot="reveal-rows" className="min-w-0 space-y-2">
                    {filtered.map(({ raw }, index) => {
                        // 后端把空串当“继承全局”；剔除两端空白再判，不能因为多了一个空格就当自定义。
                        const channelFlags = (raw.redact_flags ?? '').trim();
                        // 空串 = 继承全局默认 (后端语义), 非空 = 该渠道自定义
                        const inherits = channelFlags === '';
                        // 实际生效 = 渠道自定义值, 否则全局默认值；空串再往上翻成“全部检测器”。
                        const effectiveFlags = resolveFlags(inherits ? globalDefaultFlags : channelFlags);
                        const effectiveLabel = effectiveFlags;
                        // 覆盖状态只说已保存的范围；范围还没拿到时显示「—」，不拿「不脱敏」冒充结论。
                        const coverage = coverageByChannel.get(raw.id) ?? null;
                        const tone = coverageTone(coverage?.kind ?? null, masterEnabled);
                        const coverageText = !coverage
                            ? '—'
                            : coverage.kind === 'all'
                              ? t('coverage.all')
                              : coverage.kind === 'partial'
                                ? t('coverage.partial', { covered: coverage.covered, total: coverage.total })
                                : t('coverage.none');
                        const open = expanded === raw.id;
                        const channelStats = statsByChannel.get(raw.id);
                        return (
                            <div
                                key={raw.id}
                                style={{ animationDelay: `${Math.min(index, 8) * 30}ms` }}
                                className="min-w-0 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none"
                            >
                                {/* 手机：名称 + 覆盖徽章排在同一条水平线上（名称 truncate、徽章封顶宽度），不再上下两行错位。 */}
                                <div className="flex min-w-0 items-center gap-2 py-2">
                                    <button
                                        type="button"
                                        aria-expanded={open}
                                        onClick={() => toggleRow(raw.id)}
                                        className="flex min-h-11 min-w-0 flex-1 items-center gap-2 text-left md:min-h-9"
                                    >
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
                                        <span
                                            className={cn(
                                                'inline-flex max-w-28 shrink-0 items-center gap-1 rounded-full px-2 py-0.5 text-[10px] font-medium sm:max-w-none',
                                                tone.chip,
                                            )}
                                            title={masterEnabled ? undefined : t('channel.statusMasterDisabled')}
                                        >
                                            <span className={cn('h-1.5 w-1.5 shrink-0 rounded-full', tone.dot)} />
                                            <span className="min-w-0 truncate">{coverageText}</span>
                                        </span>
                                    </div>
                                </div>
                                {open ? (
                                    <div
                                        onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealedRow(false); }}
                                        className={cn('grid min-w-0 grid-rows-[1fr]', revealedRow && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                                    >
                                        <div className={cn('min-h-0 min-w-0', revealedRow && 'overflow-hidden')}>
                                            <div className="pt-2 pb-4">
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
                                                    onChange={(next) => patchChannel({ id: raw.id, expected_revision: raw.config_revision ?? 0, redact_flags: next })}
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
                                                            onClick={() => patchChannel({ id: raw.id, expected_revision: raw.config_revision ?? 0, redact_flags: '' })}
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
                            </div>
                        );
                    })}
                </div>
            </div>
        </div>
    );
}
