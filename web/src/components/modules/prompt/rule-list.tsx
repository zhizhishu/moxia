'use client';

import { useMemo, useState, type ReactNode } from 'react';
import { ArrowDown, ArrowUp, ChevronRight, Loader2, Plus, Search, X } from 'lucide-react';
import type { PromptRule } from '@/api/endpoints/prompt-rule';
import { Switch } from '@/components/ui/switch';
import { useRelTime } from '@/components/modules/user/components/shared';
import { Pill, btn } from '@/components/modules/user/components/ui-bits';
import { InfoTip } from '../dashboard/parts';
import { cn } from '@/lib/utils';
import { matchesRuleSearch, promptRuleCanMove, promptRuleOrdered, promptRuleScopeTags } from './rule-model';

// 提示词页唯一那张主卡（稿 03 / ui-polish-1129-plan）：
// 卡顶一行：左 灰底工作区分段（规则 N / 合并预览 / 破甲实验，三个面板都可见）· 搜索 · 右 outline「新建规则」；
// 第二行：「全部 / 已启用 / 已关闭」状态筛选紧邻列表（手机落在搜索下方）；
// 卡中通栏表格，行点击进居中弹窗编辑；卡底一行：条数 + 叠加顺序说明。
// 全页只有这一个空态位（表里一行字），不再另开空态卡片。
// 字号层级 / 留白 / 表格密度对齐用户页那张表（表头 40 高、单元格 px-3 py-3）；绿色实心只留给弹窗的「保存」。
// 手机（<768px）照用户页移动列表：一张卡一条规则，首行名字 + 状态，中间范围 / 位置 / 更新时间，末行原操作。

const th = 'h-10 px-3 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground';
const td = 'px-3 py-3 align-middle';

const TAG_STYLES: Record<string, string> = {
    plan: 'bg-primary/10 text-primary',
    channel: 'bg-sky-500/10 text-sky-700 dark:text-sky-300',
    model: 'bg-muted text-muted-foreground',
    audience: 'bg-amber-500/10 text-amber-700 dark:text-amber-300',
};

/** 全覆盖作用范围的标签文案：这些合成灰字，不高亮（Hark 11-28 12:30）。 */
const SCOPE_ALL_LABELS = new Set(['所有方案', '所有渠道', '所有模型', '所有用户']);

/** updated_at 是 RFC3339 字符串；解析不了就当作「—」，不编一个时间出来。 */
export function promptRuleUpdatedUnix(rule: PromptRule): number {
    const ts = rule.updated_at ? new Date(rule.updated_at).getTime() : NaN;
    return Number.isFinite(ts) ? Math.floor(ts / 1000) : 0;
}

/** 主卡卡顶那行：工作区分段靠左（三个面板都可见），右边放本面板的操作，第三块是紧邻列表的第二行。 */
export function PanelCardHead({ tabs, actions, second }: {
    /** 工作区分段（规则 / 合并预览 / 破甲实验）：由页面统一生成，三个面板用同一个。 */
    tabs: ReactNode;
    /** 本面板的操作（规则面板 = 搜索 + 新建规则）。 */
    actions?: ReactNode;
    /** 第二行：规则面板的状态筛选（手机落在搜索下方）。 */
    second?: ReactNode;
}) {
    return (
        <div className="border-b border-border/70">
            <div className={cn('flex flex-wrap items-center gap-2 px-3 pt-3 sm:px-4 sm:pt-4', second ? 'pb-2' : 'pb-3 sm:pb-4')}>
                <div className="min-w-0 max-w-full">{tabs}</div>
                <div className="min-w-0 flex-1" />
                {actions}
            </div>
            {second ? <div className="flex flex-wrap items-center gap-2 px-3 pb-3 sm:px-4">{second}</div> : null}
        </div>
    );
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

/** 范围 / 位置 / 更新时间这一串小字：表格行和手机卡共用，免得两处写两套。 */
function RuleMeta({ rule, planNames, channelNames, nowSec, className }: {
    rule: PromptRule;
    planNames: Map<number, string>;
    channelNames: Map<number, string>;
    nowSec: number;
    className?: string;
}) {
    const rel = useRelTime();
    const updated = promptRuleUpdatedUnix(rule);
    return (
        <div className={cn('flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground', className)}>
            <span className="min-w-0 break-words">{promptRuleScopeTags(rule, planNames, channelNames).map((tag) => tag.label).join(' · ') || '—'}</span>
            <span aria-hidden>·</span>
            <span className="shrink-0">{rule.position === 'after' ? '放在后面' : '放在前面'}</span>
            <span className="ml-auto shrink-0 tabular-nums">{updated > 0 ? rel(updated, nowSec) : '—'}</span>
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
            <td className={cn(td, 'max-w-[18rem]')}>
                {/* Hark 11-28 12:30：标签一个个竖排把行撑太高。改成横向可换行的小标签，
                    「所有方案/所有渠道/所有模型/所有用户」这类全覆盖项合成灰字不高亮，
                    只有真正收窄范围的（具体方案/渠道/模型、仅管理员、没选方案的 Key）用高亮。 */}
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
                    {tags.map((tag) => (
                        SCOPE_ALL_LABELS.has(tag.label) ? (
                            <span key={`${tag.kind}-${tag.label}`} title={tag.title} className="text-xs text-muted-foreground">
                                {tag.label}
                            </span>
                        ) : (
                            <span key={`${tag.kind}-${tag.label}`} title={tag.title} className={cn('rounded-lg px-1.5 py-0.5 text-[11px] font-semibold whitespace-normal', TAG_STYLES[tag.kind])}>
                                {tag.label}
                            </span>
                        )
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

/** 手机：一条规则一张卡（照用户页移动列表的密度）。点卡片打开居中弹窗编辑。 */
function RuleMobileCard({ rule, hasDraft, canMoveUp, canMoveDown, moveDisabled, onOpen, onToggle, onMove, togglePending, planNames, channelNames, nowSec }: {
    rule: PromptRule;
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
    const preview = rule.text.trim();
    return (
        <div
            data-rule-card={rule.id}
            role="button"
            tabIndex={0}
            aria-label={`编辑规则 ${rule.name}`}
            onClick={onOpen}
            onKeyDown={(event) => {
                if (event.key === 'Enter' || event.key === ' ') {
                    event.preventDefault();
                    onOpen();
                }
            }}
            className={cn('rounded-2xl border border-border bg-card px-3 py-2.5', !rule.enabled && 'opacity-80')}
        >
            <div className="flex min-w-0 items-center gap-2">
                <span className={cn('min-w-0 flex-1 truncate text-sm font-medium', !rule.enabled && 'text-muted-foreground')} title={rule.name}>{rule.name}</span>
                {hasDraft ? <Pill tone="warn" className="shrink-0">未保存</Pill> : null}
                <span className="shrink-0">{rule.enabled ? <Pill tone="ok">启用</Pill> : <Pill tone="off">已关闭</Pill>}</span>
            </div>
            {preview ? (
                <p className={cn('mt-1 truncate text-xs', rule.enabled ? 'text-muted-foreground' : 'text-muted-foreground/60')} title={preview}>{preview}</p>
            ) : (
                <p className="mt-1 truncate text-xs text-muted-foreground/50">（还没写内容）</p>
            )}
            <RuleMeta rule={rule} planNames={planNames} channelNames={channelNames} nowSec={nowSec} className="mt-1.5" />
            <div className="mt-2 flex items-center gap-1" onClick={(event) => event.stopPropagation()}>
                <label className="flex min-h-11 cursor-pointer items-center" title={rule.enabled ? '点开关关闭后请求原样转发' : '打开后按位置加进系统提示词'}>
                    <Switch
                        checked={rule.enabled}
                        disabled={togglePending}
                        onCheckedChange={onToggle}
                        aria-label={`${rule.enabled ? '关闭' : '启用'}规则 ${rule.name}`}
                    />
                </label>
                <button
                    type="button"
                    onClick={() => onMove('up')}
                    disabled={!canMoveUp || moveDisabled}
                    aria-label={`把规则 ${rule.name} 往前挪`}
                    title={!canMoveUp ? '上面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和上面同类规则换位置'}
                    className="inline-flex size-11 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-30"
                >
                    <ArrowUp className="size-4" />
                </button>
                <button
                    type="button"
                    onClick={() => onMove('down')}
                    disabled={!canMoveDown || moveDisabled}
                    aria-label={`把规则 ${rule.name} 往后挪`}
                    title={!canMoveDown ? '下面没有同类规则了' : moveDisabled ? '清空搜索和筛选后才能调顺序' : '和下面同类规则换位置'}
                    className="inline-flex size-11 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:cursor-not-allowed disabled:opacity-30"
                >
                    <ArrowDown className="size-4" />
                </button>
                <button type="button" onClick={onOpen} className={cn(btn, 'ml-auto h-11 px-2.5')}>
                    编辑
                    <ChevronRight className="size-4" />
                </button>
            </div>
        </div>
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
    tabs,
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
    /** 卡顶的工作区分段（规则 N / 合并预览 / 破甲实验）：由页面统一生成，三个面板共用同一个。 */
    tabs: ReactNode;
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
    // 整张卡只有一个状态位：先加载，再空表 / 无匹配，最后才是表格（手机是叠排卡片）。
    const emptyText = rules.length === 0 ? '还没有提示词规则' : '没有符合条件的规则';
    const rowProps = (rule: PromptRule) => ({
        rule,
        hasDraft: dirtyKeys.has(String(rule.id)),
        canMoveUp: promptRuleCanMove(rules, rule.id, 'up'),
        canMoveDown: promptRuleCanMove(rules, rule.id, 'down'),
        moveDisabled,
        onOpen: () => onSelect(String(rule.id)),
        onToggle: (enabled: boolean) => onToggle(rule, enabled),
        onMove: (direction: 'up' | 'down') => onMove(rule, direction),
        togglePending: togglePendingId === rule.id,
        planNames,
        channelNames,
        nowSec,
    });

    return (
        <section aria-label="规则列表" className="rounded-3xl border border-border bg-card">
            <PanelCardHead
                tabs={tabs}
                actions={(
                    <>
                        {/* Hark 11-28 12:30：状态筛选与工具行同一排（搜索框左边），不再单独占一行。 */}
                        <SegTabs value={status} onChange={setStatus} counts={counts} />
                        <label className="relative min-w-0 max-sm:w-full sm:w-56">
                            <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                            <input
                                value={query}
                                onChange={(event) => setQuery(event.target.value)}
                                placeholder="搜名字或内容"
                                aria-label="搜索规则"
                                className="h-9 w-full rounded-xl border border-input bg-background pr-9 pl-9 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring max-sm:h-11"
                            />
                            {query ? (
                                <button
                                    type="button"
                                    aria-label="清空搜索"
                                    onClick={() => setQuery('')}
                                    className="absolute top-1/2 right-1 inline-flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:text-foreground max-sm:size-11"
                                >
                                    <X className="size-4" />
                                </button>
                            ) : null}
                        </label>
                        <button type="button" className={cn(btn, 'shrink-0 max-sm:h-11')} onClick={onNew}>
                            <Plus className="size-4" />
                            新建规则
                        </button>
                    </>
                )}
            />

            {loading ? (
                <div className="flex justify-center py-12 text-muted-foreground">
                    <Loader2 className="size-5 animate-spin" />
                </div>
            ) : visible.length === 0 ? (
                <div className="px-3 py-12 text-center text-sm text-muted-foreground">{emptyText}</div>
            ) : (
                <>
                    {/* 桌面：通栏表格，操作靠右 */}
                    <div className="hidden w-full overflow-x-auto md:block">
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
                                {visible.map((rule) => (
                                    <RuleRow key={rule.id} {...rowProps(rule)} selected={selectedKey === String(rule.id)} />
                                ))}
                            </tbody>
                        </table>
                    </div>
                    {/* 手机：一条规则一张卡，密度同用户页移动列表 */}
                    <div className="space-y-2.5 p-3 md:hidden">
                        {visible.map((rule) => (
                            <RuleMobileCard key={rule.id} {...rowProps(rule)} />
                        ))}
                    </div>
                </>
            )}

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
