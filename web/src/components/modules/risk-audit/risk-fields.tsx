'use client';

import { useState, type ReactNode } from 'react';
import { ChevronRight } from 'lucide-react';
import { HelpTip } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
/**
 * 卡片。`collapsible` 缺省 false：非折叠卡片的输出与旧版逐字一致，旧调用零变化。
 * 折叠卡：头部整块可点（左侧标题 + 摘要）另有最右箭头按钮，`actions` 放在按钮外——点动作不会顺带收起；
 * 收起时 section 不撑满栅格行高、头部不画底边，children 与 footer 不渲染。
 * `defaultOpen` 缺省 true；它由 false 变 true（刚打开开关 / 出现报错 / 测试结果到达）时自动展开一次，
 * 由 true 变 false 不自动收起——不打断正在编辑的人。
 */
export function Card({ title, desc, actions, footer, children, collapsible = false, defaultOpen, summary }: {
    title: string;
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
    if (seenDefault !== initialOpen) {
        setSeenDefault(initialOpen);
        if (initialOpen && !open) setOpen(true);
    }
    const expanded = !collapsible || open;
    const toggle = () => setOpen((current) => !current);
    const headline = collapsible && !open ? (summary ?? desc) : desc;
    if (!collapsible) {
        return (
            <section className="flex h-full flex-col rounded-3xl border border-border bg-card">
                <div className="flex flex-wrap items-center gap-2 border-b border-border/60 px-4 py-4 sm:px-6">
                    <h3 className="shrink-0 text-sm font-semibold leading-5">{title}</h3>
                    {desc ? <span className="line-clamp-2 min-w-0 flex-1 break-words text-xs leading-5 text-muted-foreground">{desc}</span> : <span className="min-w-0 flex-1" />}
                    {actions}
                </div>
                {children}
                {footer ? (
                    <div className="flex flex-wrap items-center gap-2 border-t border-border/60 px-4 py-2 text-xs leading-5 text-muted-foreground sm:px-6">{footer}</div>
                ) : null}
            </section>
        );
    }
    return (
        <section className={cn('flex flex-col rounded-3xl border border-border bg-card', expanded && 'h-full')}>
            <div className={cn('flex flex-wrap items-center gap-2 px-4 py-4 sm:px-6', expanded && 'border-b border-border/60')}>
                <button type="button" onClick={toggle} aria-expanded={open} className="flex min-w-0 flex-1 flex-col items-start gap-1 text-left sm:flex-row sm:items-center sm:gap-2 max-sm:min-h-11">
                    <span className="shrink-0 text-sm font-semibold leading-5">{title}</span>
                    {headline ? (
                        <span className="w-full truncate text-xs leading-5 text-muted-foreground sm:w-auto sm:min-w-0 sm:flex-1" title={typeof headline === 'string' ? headline : undefined}>{headline}</span>
                    ) : null}
                </button>
                {actions}
                <button type="button" onClick={toggle} aria-expanded={open} aria-label={title} className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:min-h-11 max-sm:min-w-11">
                    <ChevronRight className={cn('size-4 transition-transform', open && 'rotate-90')} aria-hidden="true" />
                </button>
            </div>
            {expanded ? children : null}
            {expanded && footer ? (
                <div className="flex flex-wrap items-center gap-2 border-t border-border/60 px-4 py-2 text-xs leading-5 text-muted-foreground sm:px-6">{footer}</div>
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
    if (seenDefault !== defaultOpen) {
        setSeenDefault(defaultOpen);
        if (defaultOpen && !open) setOpen(true);
    }
    return (
        <div className={cn('min-w-0 max-w-full rounded-2xl border border-border/70 bg-muted/20', className)}>
            <div className="flex min-w-0 max-w-full items-center gap-2">
                <button type="button" aria-expanded={open} onClick={() => setOpen((current) => !current)} className="flex min-h-10 w-full min-w-0 flex-1 items-center gap-2 px-4 py-2 text-left text-xs font-medium leading-5 text-foreground max-sm:min-h-11">
                    <span className="min-w-0 flex-1 break-words">{title}</span>
                    {summary ? (
                        <span className="min-w-0 max-w-[60%] shrink truncate rounded-full bg-muted px-2 py-0.5 text-[11px] font-normal tabular-nums text-muted-foreground">{summary}</span>
                    ) : null}
                    <ChevronRight className={cn('size-4 shrink-0 text-muted-foreground transition-transform', open && 'rotate-90')} aria-hidden="true" />
                </button>
                {aside ? <span className="flex shrink-0 items-center pr-4">{aside}</span> : null}
            </div>
            {open ? <div className="min-w-0 max-w-full border-t border-border/60 p-4">{children}</div> : null}
        </div>
    );
}

export function Field({ label, tip, hint, children }: { label: string; tip?: string; hint?: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            {/* 标签行最小 20px：带/不带 HelpTip 的字段基线对齐；长词只折行不裁字。 */}
            <div className="mb-2 flex min-h-5 min-w-0 items-center gap-1 text-xs font-medium leading-5 text-muted-foreground">
                <span className="min-w-0 break-words" title={label}>{label}</span>
                {tip ? <HelpTip content={tip} /> : null}
            </div>
            {children}
            {hint ? <div className="mt-2 text-[11px] leading-5 text-muted-foreground">{hint}</div> : null}
        </div>
    );
}

export const inputCls = 'h-9 w-full rounded-xl border border-input bg-background px-4 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';

/** 卡片正文：统一 16px 内边距（桌面 24px），8pt 节奏；flex-1 把正文撑满整卡高；子项一律 min-w-0，390px 不被撑宽。 */
export function CardBody({ children, className }: { children: ReactNode; className?: string }) {
    return <div className={cn('flex-1 min-w-0 max-w-full px-4 py-4 sm:px-6', className)}>{children}</div>;
}

/** 4 / 8 / 12 列内容栅格（整行 4 字段）：子项自带 min-w-0，按档位跨 4 / 4 / 3 列。 */
export const fieldGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3';

/** 半宽卡片 / 双字段行（范围侧栏、决策/OpenAI 引擎卡）：桌面两列平分 6+6，避免右侧留半行空白。 */
export const halfFieldGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6';

/** 同上，给数字格用（手机两列）：手机 span-2、平板 span-4、桌面 span-3。 */
export const metricGridCls = 'grid min-w-0 max-w-full grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-2 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3';

/** 总览卡右侧的三枚紧凑指标（手机 / 平板 / 桌面都是 3 枚一行、平分半栏）：子项一律 min-w-0。 */
export const compactMetricGridCls = 'grid h-full min-w-0 max-w-full grid-cols-3 gap-2 [&>*]:min-w-0';

/** 指标格（总览卡 / 费用卡共用）：三枚一格等高；长数字宁可截断带 title，也不把格子撑宽。 */
export function MetricTile({ label, value, sub, title }: { label: string; value: string; sub?: string; title?: string }) {
    return (
        <div className="min-w-0 max-w-full flex h-full flex-col gap-2 rounded-2xl border border-border/70 bg-card/80 px-2 py-2 sm:px-4 sm:py-4">
            <div className="min-h-8 min-w-0 break-words text-xs leading-4 text-muted-foreground">{label}</div>
            <div className="truncate text-lg sm:text-xl font-semibold tabular-nums" title={title ?? value}>{value}</div>
            {sub ? <div className="mt-auto line-clamp-2 min-w-0 text-[11px] leading-4 text-muted-foreground" title={sub}>{sub}</div> : null}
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
export function NumberField({ value, max, step, ariaLabel, className, onCommit }: {
    value: number;
    max?: number;
    step?: number;
    ariaLabel: string;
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
            onKeyDown={(event) => { if (event.key === 'Enter') event.currentTarget.blur(); }}
            aria-label={ariaLabel}
            inputMode="decimal"
            step={step}
            className={cn(inputCls, 'tabular-nums', className)}
        />
    );
}
