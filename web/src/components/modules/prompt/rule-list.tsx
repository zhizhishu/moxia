'use client';

import { useMemo, useState } from 'react';
import { ArrowDown, ArrowUp, ChevronRight, Eye, Loader2, Plus, Search, Siren, X } from 'lucide-react';
import type { PromptRule } from '@/api/endpoints/prompt-rule';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { useRelTime } from '@/components/modules/user/components/shared';
import { InfoTip } from '../dashboard/parts';
import { cn } from '@/lib/utils';
import { matchesRuleSearch, promptRuleCanMove, promptRuleOrdered, promptRuleScopeTags } from './rule-model';

// 提示词规则表（稿 03）：整页只有这一张白卡——
// 卡顶一行：左 灰色分段 tabs（全部 / 已启用 / 已关闭）· 搜索 · 右 outline 小按钮（合并预览 / 破甲实验）+ 主按钮（新建规则）；
// 卡中通栏表格，行点击进居中弹窗编辑；卡底一行：条数 + 叠加顺序说明；空态就是表里那一行字。

const TAG_STYLES: Record<string, string> = {
    plan: 'bg-primary/10 text-primary',
    channel: 'bg-sky-500/10 text-sky-700 dark:text-sky-300',
    model: 'bg-muted text-muted-foreground',
    audience: 'bg-amber-500/10 text-amber-700 dark:text-amber-300',
};

/** updated_at 是 RFC3339 字符串；解析不了就当作「—」，不编一个时间出来。 */
export function promptRuleUpdatedUnix(rule: PromptRule): number {
    const ts = rule.updated_at ? new Date(rule.updated_at).getTime() : NaN;
    return Number.isFinite(ts) ? Math.floor(ts / 1000) : 0;
}

type StatusFilter = 'all' | 'on' | 'off';

function SegTabs({ value, onChange, counts }: {
    value: StatusFilter;
    onChange: (next: StatusFilter) => void;
    counts: { all: number; on: number; off: number };
}) {
    const options: Array<{ value: StatusFilter; label: string; count: number }> = [
        { value: 'all', label: '全部', count: counts.all },
        { value: 'on', label: '已启用', count: counts.on },
        { value: 'off', label: '已关闭', count: counts.off },
    ];
    return (
        <div role="tablist" aria-label="按状态筛选规则" className="inline-flex items-center rounded-lg bg-muted p-1 text-muted-foreground max-sm:w-full">
            {options.map((option) => (
                <button
                    key={option.value}
                    type="button"
                    role="tab"
                    aria-selected={value === option.value}
                    data-compact="true"
                    onClick={() => onChange(option.value)}
                    className={cn(
                        'inline-flex h-8 min-w-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-md px-2 text-sm font-medium transition-colors max-sm:flex-1',
                        value === option.value ? 'bg-background text-foreground shadow-sm' : 'hover:text-foreground',
                    )}
                >
                    {option.label}
                    <span className="text-xs tabular-nums text-muted-foreground">{option.count}</span>
                </button>
            ))}
        </div>
    );
}

function RuleRow({ rule, selected, hasDraft, canMoveUp, canMoveDown, moveDisabled, onOpen, onToggle, onMove, togglePending, planNames, channelNames, nowSec }: {
    rule: PromptRule;
    selected: boolean;
    hasDraft: boolean;
    canMoveUp: boolean;
    canMoveDown: boolean;
    moveDisabled: boolean;
    onOpen: () => void;
    onToggle: (enabled: boolean) => void;
    onMove: (direction: 'up' | 'down') => void;
    togglePending: boolean;
    planNames: Map<number, string>;
    channelNames: Map<number, string>;
    nowSec: number;
}) {
    const rel = useRelTime();
    const tags = promptRuleScopeTags(rule, planNames, channelNames);
    const preview = rule.text.trim();
    const updated = promptRuleUpdatedUnix(rule);
    return (
        <tr
            data-rule-row={rule.id}
            tabIndex={0}
            aria-label={`编辑规则 ${rule.name}`}
            onClick={onOpen}
            onKeyDown={(event) => {
                // 和手机卡片同一口径：Enter/Space 落在开关或上下移按钮上时不能再开一次编辑弹窗。
                if (event.target !== event.currentTarget) return;
                if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    onOpen();
                }
            }}
            className={cn(
                'cursor-pointer border-b border-border/50 align-top transition-colors last:border-b-0 hover:bg-muted/40 focus-visible:bg-muted/40 focus-visible:outline-none',
                selected && 'bg-primary/5 hover:bg-primary/10',
            )}
        >
            <td className="w-full min-w-[14rem] max-w-0 py-3 pl-4 pr-2 sm:pl-5">
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span title={rule.name} className={cn('min-w-0 truncate text-sm font-semibold', !rule.enabled && 'text-muted-foreground')}>{rule.name}</span>
                    {hasDraft ? <Badge variant="outline" className="shrink-0 border-amber-500/50 text-amber-600">未保存</Badge> : null}
                </div>
                {preview ? (
                    <div title={preview} className={cn('mt-0.5 truncate text-xs', rule.enabled ? 'text-muted-foreground' : 'text-muted-foreground/60 line-through decoration-muted-foreground/40')}>
                        {preview}
                    </div>
                ) : (
                    <div className="mt-0.5 truncate text-xs text-muted-foreground/50">（还没写内容）</div>
                )}
            </td>
            <td className="px-2 py-3">
                <span className="inline-flex items-center rounded-full border border-border px-2 py-0.5 text-xs whitespace-nowrap">
                    {rule.position === 'after' ? '后面' : '前面'}
                </span>
            </td>
            <td className="px-2 py-3">
                {/* 用户 11-28 12:51：作用范围标签放不下就换行、行高跟着长、不裁（用户 11-28 13:45 覆盖 12:51 横排一行）。
                    超宽截断，完整内容悬停各标签 title 可见。 */}
                <div className="flex max-w-[16rem] flex-wrap gap-1">
                    {tags.map((tag) => (
                        <span key={`${tag.kind}-${tag.label}`} title={tag.title} className={cn('shrink-0 whitespace-nowrap rounded-lg px-1.5 py-0.5 text-[11px] font-semibold', TAG_STYLES[tag.kind])}>
                            {tag.label}
                        </span>
                    ))}
                </div>
            </td>
            <td className="px-2 py-3" onClick={(event) => event.stopPropagation()}>
                <label className="flex cursor-pointer items-center" title={rule.enabled ? '已启用，点开关关闭后请求原样转发' : '已关闭，打开后按位置加进系统提示词'}>
                    <Switch
                        checked={rule.enabled}
                        disabled={togglePending}
                        onCheckedChange={onToggle}
                        aria-label={`${rule.enabled ? '关闭' : '启用'}规则 ${rule.name}`}
                    />
                </label>
            </td>
            <td className="px-2 py-3 text-xs whitespace-nowrap text-muted-foreground">{updated > 0 ? rel(updated, nowSec) : '—'}</td>
            <td className="py-3 pl-2 pr-4 sm:pr-5" onClick={(event) => event.stopPropagation()}>
                <div className="flex items-center justify-end gap-0.5">
                    <button
                        type="button"
                        onClick={() => onMove('up')}
                        disabled={!canMoveUp || moveDisabled}
                        aria-label={`把规则 ${rule.name} 往前挪`}
                        title={!canMoveUp ? '上面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和上面同类规则换位置'}
                        className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-30 max-sm:size-11"
                    >
                        <ArrowUp className="size-4" />
                    </button>
                    <button
                        type="button"
                        onClick={() => onMove('down')}
                        disabled={!canMoveDown || moveDisabled}
                        aria-label={`把规则 ${rule.name} 往后挪`}
                        title={!canMoveDown ? '下面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和下面同类规则换位置'}
                        className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-30 max-sm:size-11"
                    >
                        <ArrowDown className="size-4" />
                    </button>
                    <button
                        type="button"
                        onClick={onOpen}
                        aria-label={`编辑规则 ${rule.name}`}
                        title="打开编辑弹窗"
                        className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:size-11"
                    >
                        <ChevronRight className="size-4" />
                    </button>
                </div>
            </td>
        </tr>
    );
}

// 手机卡片：名字 / 摘要、放在哪、作用范围、开关、点卡片编辑（上移下移也留在卡上，手机上没有表格可点）。
// 开关和上下移都在自己的容器里 stopPropagation，点它们不会顺手把编辑弹窗打开。
function RuleCard({ rule, selected, hasDraft, canMoveUp, canMoveDown, moveDisabled, onOpen, onToggle, onMove, togglePending, planNames, channelNames, nowSec }: {
    rule: PromptRule;
    selected: boolean;
    hasDraft: boolean;
    canMoveUp: boolean;
    canMoveDown: boolean;
    moveDisabled: boolean;
    onOpen: () => void;
    onToggle: (enabled: boolean) => void;
    onMove: (direction: 'up' | 'down') => void;
    togglePending: boolean;
    planNames: Map<number, string>;
    channelNames: Map<number, string>;
    nowSec: number;
}) {
    const rel = useRelTime();
    const tags = promptRuleScopeTags(rule, planNames, channelNames);
    const preview = rule.text.trim();
    const updated = promptRuleUpdatedUnix(rule);
    const action = 'inline-flex size-11 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-30';
    return (
        <li
            data-rule-card={rule.id}
            tabIndex={0}
            aria-label={`编辑规则 ${rule.name}`}
            onClick={onOpen}
            onKeyDown={(event) => {
                // 键盘只在卡片自己被聚焦时生效：Enter/Space 落在开关或箭头按钮上时不能又开一次编辑弹窗。
                if (event.target !== event.currentTarget) return;
                if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    onOpen();
                }
            }}
            className={cn(
                'min-w-0 cursor-pointer border-b border-border/50 px-4 py-3 outline-none transition-colors last:border-b-0 active:bg-muted/40 focus-visible:bg-muted/40',
                selected && 'bg-primary/5',
            )}
        >
            <div className="flex min-w-0 items-start gap-2">
                <div className="min-w-0 flex-1">
                    <div className="flex min-w-0 items-center gap-1.5">
                        <span title={rule.name} className={cn('min-w-0 truncate text-sm font-semibold', !rule.enabled && 'text-muted-foreground')}>{rule.name}</span>
                        {hasDraft ? <Badge variant="outline" className="shrink-0 border-amber-500/50 px-1.5 py-0 text-[11px] text-amber-600">未保存</Badge> : null}
                    </div>
                    {preview ? (
                        <div title={preview} className={cn('mt-0.5 line-clamp-2 break-words text-xs', rule.enabled ? 'text-muted-foreground' : 'text-muted-foreground/60 line-through decoration-muted-foreground/40')}>
                            {preview}
                        </div>
                    ) : (
                        <div className="mt-0.5 truncate text-xs text-muted-foreground/50">（还没写内容）</div>
                    )}
                </div>
                <label className="flex shrink-0 cursor-pointer items-center" onClick={(event) => event.stopPropagation()} title={rule.enabled ? '已启用，点开关关闭后请求原样转发' : '已关闭，打开后按位置加进系统提示词'}>
                    <Switch
                        checked={rule.enabled}
                        disabled={togglePending}
                        onCheckedChange={onToggle}
                        aria-label={`${rule.enabled ? '关闭' : '启用'}规则 ${rule.name}`}
                    />
                </label>
            </div>
            <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1">
                <span className="inline-flex shrink-0 items-center rounded-full border border-border px-2 py-0.5 text-[11px] whitespace-nowrap">
                    {rule.position === 'after' ? '后面' : '前面'}
                </span>
                {tags.map((tag) => (
                    <span key={`${tag.kind}-${tag.label}`} title={tag.title} className={cn('max-w-full min-w-0 truncate rounded-lg px-1.5 py-0.5 text-[11px] font-semibold', TAG_STYLES[tag.kind])}>
                        {tag.label}
                    </span>
                ))}
            </div>
            <div className="mt-2 flex min-w-0 items-center gap-2">
                <span className="min-w-0 flex-1 truncate text-[11px] text-muted-foreground">{updated > 0 ? `${rel(updated, nowSec)}更新` : '点卡片编辑'}</span>
                <div className="flex shrink-0 items-center gap-0.5" onClick={(event) => event.stopPropagation()}>
                    <button
                        type="button"
                        onClick={() => onMove('up')}
                        disabled={!canMoveUp || moveDisabled}
                        aria-label={`把规则 ${rule.name} 往前挪`}
                        title={!canMoveUp ? '上面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和上面同类规则换位置'}
                        className={action}
                    >
                        <ArrowUp className="size-4" />
                    </button>
                    <button
                        type="button"
                        onClick={() => onMove('down')}
                        disabled={!canMoveDown || moveDisabled}
                        aria-label={`把规则 ${rule.name} 往后挪`}
                        title={!canMoveDown ? '下面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和下面同类规则换位置'}
                        className={action}
                    >
                        <ArrowDown className="size-4" />
                    </button>
                    <button
                        type="button"
                        onClick={onOpen}
                        aria-label={`编辑规则 ${rule.name}`}
                        title="打开编辑弹窗"
                        className={action}
                    >
                        <ChevronRight className="size-4" />
                    </button>
                </div>
            </div>
        </li>
    );
}

export function RuleList({
    rules,
    loading,
    selectedKey,
    togglePendingId,
    dirtyKeys,
    onSelect,
    onNew,
    onToggle,
    onMove,
    reorderPending,
    onPreview,
    onRedteam,
    planNames,
    channelNames,
}: {
    rules: PromptRule[];
    loading: boolean;
    /** 弹窗正在编辑的规则 key：规则 id 字符串或 NEW_RULE_KEY；null = 弹窗关着。 */
    selectedKey: string | null;
    togglePendingId: number | null;
    dirtyKeys: Set<string>;
    onSelect: (key: string) => void;
    onNew: () => void;
    onToggle: (rule: PromptRule, enabled: boolean) => void;
    onMove: (rule: PromptRule, direction: 'up' | 'down') => void;
    reorderPending: boolean;
    /** 顶行的两个 outline 小按钮：切到合并预览 / 破甲实验（两个面板常驻挂载，切走不丢状态）。 */
    onPreview: () => void;
    onRedteam: () => void;
    planNames: Map<number, string>;
    channelNames: Map<number, string>;
}) {
    const [query, setQuery] = useState('');
    const [status, setStatus] = useState<StatusFilter>('all');
    const nowSec = useMemo(() => Math.floor(Date.now() / 1000), []);

    const counts = useMemo(() => {
        const on = rules.filter((rule) => rule.enabled).length;
        return { all: rules.length, on, off: rules.length - on };
    }, [rules]);

    const filtered = useMemo(
        () => rules.filter((rule) => (status === 'all' || (status === 'on' ? rule.enabled : !rule.enabled)) && matchesRuleSearch(query, rule)),
        [rules, status, query],
    );
    // 表格顺序就是真实叠加顺序（全局 → 方案 → 模型 → 渠道；同级按 sort、id），不另排一套。
    const visible = useMemo(() => promptRuleOrdered(filtered), [filtered]);
    // 有搜索/筛选时表里不是全量，上移下移会跳过看不见的规则，所以先禁用并说明原因。
    const moveDisabled = query.trim() !== '' || status !== 'all' || reorderPending;

    return (
        <section aria-label="规则列表" className="min-w-0 max-w-full overflow-hidden rounded-3xl border border-border bg-card">
            <div className="flex min-w-0 flex-wrap items-center gap-2 border-b border-border/60 px-4 py-3 sm:px-5">
                <SegTabs value={status} onChange={setStatus} counts={counts} />
                <div className="min-w-0 flex-1" />
                <label className="relative min-w-0 max-sm:w-full sm:w-56">
                    <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
                    <input
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                        placeholder="搜名字或内容"
                        aria-label="搜索规则"
                        className="h-9 w-full rounded-xl border border-input bg-background pl-9 pr-9 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring max-sm:h-11"
                    />
                    {query ? (
                        <button
                            type="button"
                            aria-label="清空搜索"
                            data-compact="true"
                            onClick={() => setQuery('')}
                            className="absolute right-1 top-1/2 inline-flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:text-foreground max-sm:size-11"
                        >
                            <X className="size-4" />
                        </button>
                    ) : null}
                </label>
                <Button type="button" size="sm" variant="outline" className="h-9 shrink-0 rounded-xl px-3 max-sm:h-11" onClick={onPreview}>
                    <Eye className="size-4" />
                    合并预览
                </Button>
                <Button type="button" size="sm" variant="outline" className="h-9 shrink-0 rounded-xl px-3 max-sm:h-11" onClick={onRedteam}>
                    <Siren className="size-4" />
                    破甲实验
                </Button>
                <Button type="button" size="sm" className="h-9 shrink-0 rounded-xl px-3 max-sm:h-11" onClick={onNew}>
                    <Plus className="size-4" />
                    新建规则
                </Button>
            </div>

            {/* 手机（<640px）：一张卡一条规则，用同一份 visible 顺序；下面那张 52rem 的表格在窄屏会把页面撑宽，这里不渲染。 */}
            <div className="min-w-0 sm:hidden">
                {loading ? (
                    <div className="flex justify-center py-12 text-muted-foreground">
                        <Loader2 className="mx-auto size-5 animate-spin" />
                    </div>
                ) : visible.length === 0 ? (
                    <div className="px-4 py-12 text-center text-sm text-muted-foreground">
                        {rules.length === 0 ? (
                            <span className="inline-flex flex-col items-center gap-3">
                                <span>还没有规则。新建一条，写好内容，选好作用范围再保存。</span>
                                <Button type="button" size="sm" className="rounded-xl" onClick={onNew}>
                                    <Plus className="size-4" />
                                    新建规则
                                </Button>
                            </span>
                        ) : (
                            '没有符合条件的规则'
                        )}
                    </div>
                ) : (
                    <ul aria-label="规则卡片列表" className="min-w-0">
                        {visible.map((rule) => (
                            <RuleCard
                                key={rule.id}
                                rule={rule}
                                selected={selectedKey === String(rule.id)}
                                hasDraft={dirtyKeys.has(String(rule.id))}
                                canMoveUp={promptRuleCanMove(rules, rule.id, 'up')}
                                canMoveDown={promptRuleCanMove(rules, rule.id, 'down')}
                                moveDisabled={moveDisabled}
                                onOpen={() => onSelect(String(rule.id))}
                                onToggle={(enabled) => onToggle(rule, enabled)}
                                onMove={(direction) => onMove(rule, direction)}
                                togglePending={togglePendingId === rule.id}
                                planNames={planNames}
                                channelNames={channelNames}
                                nowSec={nowSec}
                            />
                        ))}
                    </ul>
                )}
            </div>

            {/* 桌面（>=640px）：原表格完全不动，横向滚动留在卡里，不外溢到页面。 */}
            <div className="hidden w-full max-w-full overflow-x-auto sm:block">
                <table className="w-full min-w-[52rem] text-sm">
                    <thead>
                        <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                            <th className="py-2 pl-4 pr-2 font-medium sm:pl-5">规则</th>
                            <th className="w-[72px] px-2 py-2 font-medium">放在</th>
                            <th className="px-2 py-2 font-medium">作用范围</th>
                            <th className="w-[80px] px-2 py-2 font-medium">状态</th>
                            <th className="w-[104px] px-2 py-2 font-medium">更新</th>
                            <th className="w-[132px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5"><span className="sr-only">操作</span></th>
                        </tr>
                    </thead>
                    <tbody>
                        {loading ? (
                            <tr>
                                <td colSpan={6} className="py-12 text-center text-muted-foreground">
                                    <Loader2 className="mx-auto size-5 animate-spin" />
                                </td>
                            </tr>
                        ) : visible.length === 0 ? (
                            <tr>
                                <td colSpan={6} className="px-4 py-12 text-center text-sm text-muted-foreground sm:px-5">
                                    {rules.length === 0 ? (
                                        <span className="inline-flex flex-col items-center gap-3">
                                            <span>还没有规则。新建一条，写好内容，选好作用范围再保存。</span>
                                            <Button type="button" size="sm" className="rounded-xl" onClick={onNew}>
                                                <Plus className="size-4" />
                                                新建规则
                                            </Button>
                                        </span>
                                    ) : (
                                        '没有符合条件的规则'
                                    )}
                                </td>
                            </tr>
                        ) : (
                            visible.map((rule) => (
                                <RuleRow
                                    key={rule.id}
                                    rule={rule}
                                    selected={selectedKey === String(rule.id)}
                                    hasDraft={dirtyKeys.has(String(rule.id))}
                                    canMoveUp={promptRuleCanMove(rules, rule.id, 'up')}
                                    canMoveDown={promptRuleCanMove(rules, rule.id, 'down')}
                                    moveDisabled={moveDisabled}
                                    onOpen={() => onSelect(String(rule.id))}
                                    onToggle={(enabled) => onToggle(rule, enabled)}
                                    onMove={(direction) => onMove(rule, direction)}
                                    togglePending={togglePendingId === rule.id}
                                    planNames={planNames}
                                    channelNames={channelNames}
                                    nowSec={nowSec}
                                />
                            ))
                        )}
                    </tbody>
                </table>
            </div>

            <div className="flex min-w-0 flex-wrap items-center gap-2 border-t border-border/60 px-4 py-2 text-xs text-muted-foreground sm:px-5">
                <span>共 {rules.length} 条 · {counts.on} 条启用</span>
                <span className="ml-auto flex min-w-0 items-center gap-1">
                    按叠加顺序排列，越靠下越靠外
                    <InfoTip label="叠加顺序说明">
                        表从上到下就是加进系统提示词的先后：越靠下的规则越靠外。同一类规则之间用 ↑ ↓ 调先后；范围选「所有方案 + 所有渠道 + 所有模型」就是那条全局规则。
                    </InfoTip>
                </span>
            </div>
        </section>
    );
}
