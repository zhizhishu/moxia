'use client';

import { useState, type ReactNode } from 'react';
import { ChevronRight } from 'lucide-react';
import { HelpTip } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { NumberTicker } from '../../ui/number-ticker';
import { MicroBars } from '../../ui/micro-bars';
/**
 * 卡片。`collapsible` 缺省 false：非折叠卡片的输出与旧版逐字一致，旧调用零变化。
 * 折叠卡：头部整块可点（左侧标题 + 摘要）另有最右箭头按钮，`actions` 放在按钮外——点动作不会顺带收起；
 * 收起时 section 不撑满栅格行高、头部不画底边，children 与 footer 不渲染。
 * `defaultOpen` 缺省 true；它由 false 变 true（刚打开开关 / 出现报错 / 测试结果到达）时自动展开一次，
 * 由 true 变 false 不自动收起——不打断正在编辑的人。
 */
export function Card({ title, step, actions, footer, children, collapsible = false, defaultOpen, summary }: {
    title: string;
    step?: '①' | '②' | '③';
    /** 仅保留在类型里兼容旧调用：描述不再渲染（R2 零解释文案）。 */
    desc?: string;
    actions?: ReactNode;
    footer?: ReactNode;
    children: ReactNode;
    collapsible?: boolean;
    defaultOpen?: boolean;
    /** 收起时头部的一行摘要（纯文字/胶囊，不放可交互元素）。 */
    summary?: ReactNode;
}) {
    const initialOpen = defaultOpen ?? true;
    const [open, setOpen] = useState(initialOpen);
    const [seenDefault, setSeenDefault] = useState(initialOpen);
    // 只有用户点开 / 自动展开的那一次才播 0fr→1fr；首屏直接挂载不播，不抖版面。
    const [revealed, setRevealed] = useState(false);
    if (seenDefault !== initialOpen) {
        setSeenDefault(initialOpen);
        if (initialOpen && !open) {
            setOpen(true);
            setRevealed(true);
        }
    }
    const expanded = !collapsible || open;
    const toggle = () => {
        setOpen((current) => !current);
        setRevealed(true);
    };
    const headline = collapsible && !open ? summary : undefined;
    const number = step && <span aria-hidden="true" className="shrink-0 text-lg font-semibold leading-5 text-primary">{step}</span>;
    const header = 'flex flex-wrap items-center gap-x-2 gap-y-1 px-4 pt-4 pb-4 sm:px-6 sm:pt-6';
    const heading = step ? 'min-w-0 break-words text-sm font-semibold leading-5' : 'shrink-0 text-sm font-semibold leading-5';
    const headerClass = step ? cn(header, 'min-w-0 max-w-full gap-y-2') : header;
    if (!collapsible) {
        return (
            <section className="flex h-full flex-col rounded-3xl border border-border bg-card">
                <div className={headerClass}>
                    {number}
                    <h3 className={heading}>{title}</h3>
                    {actions}
                </div>
                {children}
                {footer ? (
                    <div className="flex flex-wrap items-center gap-2 px-4 pb-4 text-xs leading-5 text-muted-foreground sm:px-6 sm:pb-6">{footer}</div>
                ) : null}
            </section>
        );
    }
    return (
        <section className={cn('flex flex-col rounded-3xl border border-border bg-card', expanded && 'h-full')}>
            <div className={headerClass}>
                <button type="button" onClick={toggle} aria-expanded={open} className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 text-left max-sm:min-h-11">
                    {number}
                    <span className={heading}>{title}</span>
                    {headline ? (
                        <span className="basis-full min-w-0 text-xs text-muted-foreground [overflow-wrap:anywhere]" title={typeof headline === 'string' ? headline : undefined}>{headline}</span>
                    ) : null}
                </button>
                {!step && actions}
                <button type="button" onClick={toggle} aria-expanded={open} aria-label={title} className="ml-auto inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:min-h-11 max-sm:min-w-11">
                    <ChevronRight
                        className={cn(
                            'size-4 transition-transform motion-reduce:transition-none',
                            open ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                        )}
                        aria-hidden="true"
                    />
                </button>
                {step && actions}
            </div>
            {expanded ? (
                <div
                    onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealed(false); }}
                    className={cn('grid min-w-0 flex-1 grid-rows-[1fr]', revealed && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                >
                    <div className={cn('flex min-h-0 min-w-0 flex-col', revealed && 'overflow-hidden')}>{children}</div>
                </div>
            ) : null}
            {expanded && footer ? (
                <div className="flex flex-wrap items-center gap-2 px-4 pb-4 text-xs leading-5 text-muted-foreground sm:px-6 sm:pb-6">{footer}</div>
            ) : null}
        </section>
    );
}

/**
 * 轻量折叠区（卡片里的次级区块）：默认收起，收起时只留标题行 + 可选摘要胶囊。
 * `aside` 在标题按钮外渲染，专给 HelpTip 这种自带按钮的元素用——按钮不能套按钮。
 * `defaultOpen` 由 false 变 true 时自动展开一次（报错字段永不被藏住）。
 */
export function Disclosure({ title, summary, aside, defaultOpen = false, className, children }: {
    title: ReactNode;
    summary?: ReactNode;
    aside?: ReactNode;
    defaultOpen?: boolean;
    className?: string;
    children: ReactNode;
}) {
    const [open, setOpen] = useState(defaultOpen);
    const [seenDefault, setSeenDefault] = useState(defaultOpen);
    // 同 Card：只有点开 / 自动展开那一次播高度动画，结束后撤掉 overflow-hidden（不裁焦点环）。
    const [revealed, setRevealed] = useState(false);
    if (seenDefault !== defaultOpen) {
        setSeenDefault(defaultOpen);
        if (defaultOpen && !open) {
            setOpen(true);
            setRevealed(true);
        }
    }
    return (
        <div className={cn('min-w-0 max-w-full', className)}>
            <div className="flex min-w-0 max-w-full items-center gap-2">
                <button type="button" aria-expanded={open} onClick={() => { setOpen((current) => !current); setRevealed(true); }} className="flex min-h-11 w-full min-w-0 flex-1 items-center gap-2 rounded-lg py-2 text-left text-sm font-medium leading-5 hover:bg-muted/30">
                    <span className="min-w-0 flex-1 break-words">{title}</span>
                    {summary ? (
                        <span className="min-w-0 max-w-[50%] shrink truncate text-xs font-normal tabular-nums text-muted-foreground">{summary}</span>
                    ) : null}
                    <ChevronRight
                        className={cn(
                            'size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none',
                            open ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                        )}
                        aria-hidden="true"
                    />
                </button>
                {aside ? <span className="flex shrink-0 items-center">{aside}</span> : null}
            </div>
            {open ? (
                <div
                    onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealed(false); }}
                    className={cn('grid min-w-0 grid-rows-[1fr]', revealed && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none')}
                >
                    <div className={cn('min-h-0 min-w-0', revealed && 'overflow-hidden')}>
                        <div className="min-w-0 max-w-full pt-2">{children}</div>
                    </div>
                </div>
            ) : null}
        </div>
    );
}

export function Field({ label, tip, children }: { label: string; tip?: string; hint?: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            {/* 标签行最小 20px：带/不带 HelpTip 的字段基线对齐；长词只折行不裁字。hint 不再渲染（R2）。 */}
            <div className="mb-2 flex min-h-5 min-w-0 items-center gap-1 text-xs font-medium leading-5 text-muted-foreground">
                <span className="min-w-0 break-words" title={label}>{label}</span>
                {tip ? <HelpTip content={tip} /> : null}
            </div>
            {children}
        </div>
    );
}

export const inputCls = 'h-9 w-full rounded-xl border border-input bg-background px-4 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';

/** 卡片正文：统一 16px 内边距（桌面 24px），8pt 节奏；flex-1 把正文撑满整卡高；子项一律 min-w-0，390px 不被撑宽。 */
export function CardBody({ children, className }: { children: ReactNode; className?: string }) {
    return <div className={cn('flex-1 min-w-0 max-w-full px-4 pb-4 sm:px-6 sm:pb-6', className)}>{children}</div>;
}

/** 4 / 8 / 12 列内容栅格（整行 4 字段）：子项自带 min-w-0，按档位跨 4 / 4 / 3 列。 */
export const fieldGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3';

/** 半宽卡片 / 双字段行（范围侧栏、决策/OpenAI 引擎卡）：桌面两列平分 6+6，避免右侧留半行空白。 */
export const halfFieldGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6';

/** 同上，给数字格用（手机两列）：手机 span-2、平板 span-4、桌面 span-3。 */
export const metricGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-2 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3';

/** 总览卡右侧的三枚紧凑指标（手机 / 平板 / 桌面都是 3 枚一行、平分半栏）：子项一律 min-w-0。 */
export const compactMetricGridCls = 'grid min-w-0 grid-cols-1 gap-4 sm:grid-cols-3 sm:gap-6';

/**
 * 指标格（总览卡 / 费用卡共用）。`plain`（缺省）保持旧输出：无边框无底色，标签一行不折、数值不截断；
 * `kpi` 是总览的三格等宽版式：`data-slot="kpi-cell"` 让相邻格自动画内缩发丝，数字按位滚动、下面接真每日微柱。
 * `sub` 保留在类型里但不再渲染（R2）。
 */
export function MetricTile({ label, value, title, variant = 'plain', series }: {
    label: string;
    value: string;
    sub?: string;
    title?: string;
    variant?: 'plain' | 'kpi';
    /** 近 7 天每日值（旧 → 新）；只有 kpi 且值可解析时才画微柱。 */
    series?: number[];
}) {
    if (variant === 'kpi') {
        // 「—」= 请求中 / 报错 / 无数据：不滚动数位、不画柱（绝不拿假柱冒充）。
        const numeric = /^-?\d+(?:\.\d+)?$/.test(value);
        return (
            <div data-slot="kpi-cell" className="relative min-w-0 px-3 pb-3 pt-2 sm:px-4 sm:pb-4">
                <div className="truncate text-xs leading-4 text-muted-foreground" title={label}>{label}</div>
                <div className={cn('mt-1 flex h-8 items-center text-2xl font-semibold leading-8 tracking-tight tabular-nums lg:h-9 lg:text-3xl lg:leading-9', !numeric && 'font-medium text-muted-foreground')} title={title ?? value}>
                    {numeric ? <NumberTicker value={value} /> : value}
                </div>
                {numeric && series && series.length > 0 ? <MicroBars values={series} label={label} className="mt-2" /> : null}
            </div>
        );
    }
    return (
        <div className="flex min-w-0 flex-col gap-2 max-sm:flex-row max-sm:items-baseline max-sm:justify-between">
            <div className="whitespace-nowrap text-xs text-muted-foreground">{label}</div>
            <div className="text-2xl font-semibold leading-none tabular-nums" title={title ?? value}>{value}</div>
        </div>
    );
}

/** RFC3339（后端 time.Time）→ 本地时间；空/解析不了显示「—」，不猜时间。 */
export function formatRecordTime(iso?: string): string {
    if (!iso) return '—';
    const date = new Date(iso);
    if (Number.isNaN(date.getTime())) return '—';
    return date.toLocaleString();
}

/** 命中规则：后端存的是逗号串，这里拆成「·」分隔的一行。 */
export function formatRulesHit(rulesHit?: string): string {
    const ids = (rulesHit ?? '').split(',').map((id) => id.trim()).filter(Boolean);
    return ids.length > 0 ? ids.join(' · ') : '—';
}

/** 分数：只显示真有的值（omitempty 时后端不发字段，0 也当没有）。 */
export function formatScore(score?: number): string {
    return score && score > 0 ? score.toFixed(2) : '—';
}

/** 数值输入：失焦才提交，空 = 0；非法值原样退回已保存值（与熔断页的数值键同一套）。 */
export function NumberField({ value, max, step, ariaLabel, placeholder = '—', className, onCommit }: {
    value: number;
    max?: number;
    step?: number;
    ariaLabel: string;
    placeholder?: string;
    className?: string;
    onCommit: (next: number) => void;
}) {
    const server = value > 0 ? String(value) : '';
    const [text, setText] = useState(server);
    const [seenServer, setSeenServer] = useState(server);
    if (server !== seenServer) {
        setSeenServer(server);
        setText(server);
    }
    const commit = () => {
        const raw = text.trim();
        const next = raw === '' ? 0 : Number(raw);
        if (!Number.isFinite(next) || next < 0 || (max !== undefined && next > max)) {
            setText(server);
            return;
        }
        if (next === value) return;
        onCommit(next);
    };
    return (
        <input
            value={text}
            onChange={(event) => setText(event.target.value)}
            onBlur={commit}
            onKeyDown={(event) => {
                if (event.key === 'Enter') event.currentTarget.blur();
                if (event.key === 'Escape') setText(server);
            }}
            aria-label={ariaLabel}
            inputMode="decimal"
            placeholder={placeholder}
            step={step}
            className={cn(inputCls, 'tabular-nums', className)}
        />
    );
}
