'use client';

// 提示词模块内的三个动效小件（不新增 ui/ 依赖，行为全由 globals 的 data-slot 语义规则画）：
// GlideTabs = M6 单一 pill 滑块分段，StateLabel = M3 防跳宽状态栈，Collapse = M2 连续高度折叠。
import { useState, type CSSProperties, type ReactNode } from 'react';
import type { LucideIcon } from 'lucide-react';
import { cn } from '@/lib/utils';

export type GlideTabOption<T extends string> = {
    value: T;
    label: string;
    /** 分段右侧的计数（状态筛选用）。 */
    count?: number;
    /** 桌面才画的小图标：390px 一行放不下图标 + 文字。 */
    icon?: LucideIcon;
};

/** M6：等宽分段 + 单一 pill 纯 CSS 变量滑动（--seg-n / --seg-i），零 DOM 测量、零 hook。 */
export function GlideTabs<T extends string>({ value, options, onChange, ariaLabel, className }: {
    value: T;
    options: ReadonlyArray<GlideTabOption<T>>;
    onChange: (value: T) => void;
    ariaLabel: string;
    className?: string;
}) {
    const idx = options.findIndex((option) => option.value === value);
    return (
        <div
            role="tablist"
            aria-label={ariaLabel}
            data-slot="seg-glide"
            style={{ '--seg-n': options.length, '--seg-i': Math.max(0, idx), '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
            className={cn('inline-grid max-w-full min-w-0 grid-flow-col auto-cols-fr items-center rounded-xl bg-muted p-0.5', className)}
        >
            {idx < 0 ? null : <span aria-hidden="true" data-seg-pill="" />}
            {options.map((option) => {
                const active = option.value === value;
                const Icon = option.icon;
                return (
                    <button
                        key={option.value}
                        type="button"
                        role="tab"
                        aria-selected={active}
                        onClick={() => onChange(option.value)}
                        className={cn(
                            'inline-flex min-w-0 items-center justify-center gap-1 whitespace-nowrap rounded-[10px] px-2 py-1.5 text-xs font-medium transition-colors max-md:min-h-11 sm:px-3 sm:text-sm',
                            active ? 'text-foreground' : 'text-muted-foreground hover:text-foreground',
                        )}
                    >
                        {Icon ? <Icon className="hidden size-4 shrink-0 sm:block" aria-hidden="true" /> : null}
                        <span className="min-w-0 truncate">{option.label}</span>
                        {option.count === undefined ? null : <span className="shrink-0 text-xs tabular-nums text-muted-foreground">{option.count}</span>}
                    </button>
                );
            })}
        </div>
    );
}

/** M3：每个可能标签各留一个无文本 ghost 锁住最宽值；key={label} 让换字时重播 220ms 入场。 */
export function StateLabel({ label, ghosts }: { label: string; ghosts: ReadonlyArray<string> }) {
    return (
        <span data-slot="state-stack">
            <span key={label} data-state-label="">{label}</span>
            {ghosts.map((ghost) => <span key={`ghost-${ghost}`} aria-hidden="true" data-ghost={ghost} />)}
        </span>
    );
}

/** M2：只在打开的那一次播 0fr→1fr，播完撤掉 overflow-hidden，焦点环不被裁；关闭即不渲染。 */
export function Collapse({ open, className, children }: { open: boolean; className?: string; children: ReactNode }) {
    const [revealed, setRevealed] = useState(false);
    const [wasOpen, setWasOpen] = useState(open);
    if (wasOpen !== open) {
        setWasOpen(open);
        if (open) setRevealed(true);
    }
    if (!open) return null;
    return (
        <div
            data-slot="reveal-rows"
            onAnimationEnd={(event) => { if (event.target === event.currentTarget) setRevealed(false); }}
            className={cn('grid min-w-0 grid-rows-[1fr]', revealed && 'animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none', className)}
        >
            <div className={cn('min-h-0 min-w-0', revealed && 'overflow-hidden')}>{children}</div>
        </div>
    );
}
