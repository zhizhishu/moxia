'use client';

import { useMemo, useState } from 'react';
import { ArrowDown, ArrowUp, ChevronRight, Eye, Loader2, Plus, Search, Siren, X } from 'lucide-react';
import type { PromptRule } from '@/api/endpoints/prompt-rule';
import { Switch } from '@/components/ui/switch';
import { useRelTime } from '@/components/modules/user/components/shared';
import { Pill, btn } from '@/components/modules/user/components/ui-bits';
import { InfoTip } from '../dashboard/parts';
import { cn } from '@/lib/utils';
import { matchesRuleSearch, promptRuleCanMove, promptRuleOrdered, promptRuleScopeTags } from './rule-model';

// 提示词规则表（稿 03）：整页只有这一张白卡——
// 卡顶一行：左 灰色分段 tabs（全部 / 已启用 / 已关闭）· 搜索 · 右 outline 小按钮（合并预览 / 破甲实验 / 新建规则）；
// 卡中通栏表格，行点击进居中弹窗编辑；卡底一行：条数 + 叠加顺序说明。
// 全页只有这一个空态位（表里一行字），不再另开空态卡片。
// 字号层级 / 留白 / 表格密度对齐用户页那张表（表头 40 高、单元格 px-3 py-3）；绿色实心只留给弹窗的「保存」。

const th = 'h-10 px-3 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground';
const td = 'px-3 py-3 align-middle';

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
        <div role="tablist" aria-label="按状态筛选规则" className="inline-flex h-9 items-center rounded-lg bg-muted p-[3px] text-muted-foreground max-sm:h-13 max-sm:p-1">
            {options.map((option) => (
                <button
                    key={option.value}
                    type="button"
                    role="tab"
                    aria-selected={value === option.value}
                    onClick={() => onChange(option.value)}
                    className={cn(
                        'inline-flex h-full items-center gap-1.5 rounded-md px-3 text-sm font-medium whitespace-nowrap transition-colors',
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
                if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    onOpen();
                }
            }}
            className={cn(
                'cursor-pointer border-b border-border/70 transition-colors last:border-b-0 hover:bg-muted/30 focus-visible:bg-muted/30 focus-visible:outline-none',
                selected && 'bg-primary/5 hover:bg-primary/10',
            )}
        >
            <td className={cn(td, 'w-full min-w-[14rem] max-w-0')}>
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span title={rule.name} className={cn('min-w-0 truncate text-sm font-medium', !rule.enabled && 'text-muted-foreground')}>{rule.name}</span>
                    {hasDraft ? <Pill tone="warn" className="shrink-0">未保存</Pill> : null}
                </div>
                {preview ? (
                    <div title={preview} className={cn('mt-0.5 truncate text-xs', rule.enabled ? 'text-muted-foreground' : 'text-muted-foreground/60 line-through decoration-muted-foreground/40')}>
                        {preview}
                    </div>
                ) : (
                    <div className="mt-0.5 truncate text-xs text-muted-foreground/50">（还没写内容）</div>
                )}
            </td>
            <td className={td}>
                <Pill className="font-normal">{rule.position === 'after' ? '后面' : '前面'}</Pill>
            </td>
            <td className={td}>
                <div className="flex flex-wrap gap-1">
                    {tags.map((tag) => (
                        <span key={`${tag.kind}-${tag.label}`} title={tag.title} className={cn('rounded-lg px-1.5 py-0.5 text-[11px] font-semibold', TAG_STYLES[tag.kind])}>
                            {tag.label}
                        </span>
                    ))}
                </div>
            </td>
            <td className={td} onClick={(event) => event.stopPropagation()}>
                <label className="flex cursor-pointer items-center" title={rule.enabled ? '已启用，点开关关闭后请求原样转发' : '已关闭，打开后按位置加进系统提示词'}>
                    <Switch
                        checked={rule.enabled}
                        disabled={togglePending}
                        onCheckedChange={onToggle}
                        aria-label={`${rule.enabled ? '关闭' : '启用'}规则 ${rule.name}`}
                    />
                </label>
            </td>
            <td className={cn(td, 'text-xs whitespace-nowrap text-muted-foreground')}>{updated > 0 ? rel(updated, nowSec) : '—'}</td>
            <td className={cn(td, 'text-right')} onClick={(event) => event.stopPropagation()}>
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
        <section aria-label="规则列表" className="rounded-3xl border border-border bg-card">
            <div className="flex flex-wrap items-center gap-2 border-b border-border/70 p-4">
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
                            onClick={() => setQuery('')}
                            className="absolute right-1 top-1/2 inline-flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:text-foreground max-sm:size-11"
                        >
                            <X className="size-4" />
                        </button>
                    ) : null}
                </label>
                <button type="button" className={cn(btn, 'shrink-0 max-sm:h-11')} onClick={onPreview}>
                    <Eye className="size-4" />
                    合并预览
                </button>
                <button type="button" className={cn(btn, 'shrink-0 max-sm:h-11')} onClick={onRedteam}>
                    <Siren className="size-4" />
                    破甲实验
                </button>
                <button type="button" className={cn(btn, 'shrink-0 max-sm:h-11')} onClick={onNew}>
                    <Plus className="size-4" />
                    新建规则
                </button>
            </div>

            <div className="w-full overflow-x-auto">
                <table className="w-full min-w-[52rem] text-sm">
                    <thead>
                        <tr className="border-b border-border/70">
                            <th className={th}>规则</th>
                            <th className={cn(th, 'w-[72px]')}>放在</th>
                            <th className={th}>作用范围</th>
                            <th className={cn(th, 'w-[80px]')}>状态</th>
                            <th className={cn(th, 'w-[104px]')}>更新</th>
                            <th className={cn(th, 'w-[132px] text-right')}><span className="sr-only">操作</span></th>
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
                                <td colSpan={6} className="px-3 py-12 text-center text-sm text-muted-foreground">
                                    {rules.length === 0 ? (
                                        <span className="inline-flex flex-col items-center gap-3">
                                            <span>还没有规则。新建一条，写好内容，选好作用范围再保存。</span>
                                            <button type="button" className={btn} onClick={onNew}>
                                                <Plus className="size-4" />
                                                新建规则
                                            </button>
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

            <div className="flex flex-wrap items-center gap-2 border-t border-border/70 px-4 py-2.5 text-xs text-muted-foreground">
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
