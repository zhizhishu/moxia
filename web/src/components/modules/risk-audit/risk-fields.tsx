'use client';

import { useState, type ReactNode } from 'react';
import { HelpTip } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
export function Card({ title, desc, actions, footer, children }: {
    title: string;
    desc?: string;
    actions?: ReactNode;
    footer?: ReactNode;
    children: ReactNode;
}) {
    return (
        <section className="rounded-3xl border border-border bg-card">
            <div className="flex flex-wrap items-center gap-2 border-b border-border/60 px-4 py-3 sm:px-5">
                <h3 className="shrink-0 text-sm font-semibold leading-5">{title}</h3>
                {desc ? <span className="min-w-0 flex-1 truncate text-xs leading-5 text-muted-foreground">{desc}</span> : <span className="min-w-0 flex-1" />}
                {actions}
            </div>
            {children}
            {footer ? (
                <div className="flex flex-wrap items-center gap-2 border-t border-border/60 px-4 py-2 text-xs leading-5 text-muted-foreground sm:px-5">{footer}</div>
            ) : null}
        </section>
    );
}

export function Field({ label, tip, hint, children }: { label: string; tip?: string; hint?: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            {/* 标签行固定 20px 行盒：带/不带 HelpTip 的字段高度一致，同一行里的输入框基线对齐。 */}
            <div className="mb-1.5 flex h-5 min-w-0 items-center gap-1 text-xs font-medium leading-5 text-muted-foreground">
                <span className="min-w-0 truncate" title={label}>{label}</span>
                {tip ? <HelpTip content={tip} /> : null}
            </div>
            {children}
            {hint ? <div className="mt-1.5 text-[11px] leading-5 text-muted-foreground">{hint}</div> : null}
        </div>
    );
}

export const inputCls = 'h-9 w-full rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';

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
