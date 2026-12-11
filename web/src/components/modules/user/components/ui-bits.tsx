'use client';

import type { CSSProperties, ReactNode } from 'react';
import { Check, CircleHelp, Minus } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

// 用户页自己用的几个小零件。HelpTip 现在走项目里现成的 Popover（FacetFilter / 到期日选择器同一套）：
// 提示内容挂在 portal 上，不会被抽屉里 overflow-y-auto 的滚动区裁掉，位置由 Radix 自己避让。

export function Tip({ content, children, className, side = 'bottom', align = 'start' }: {
    content: ReactNode;
    children: ReactNode;
    className?: string;
    side?: 'top' | 'bottom';
    align?: 'start' | 'end' | 'center';
}) {
    return (
        <span className={cn('group/tip relative inline-flex', className)}>
            {children}
            <span
                role="tooltip"
                className={cn(
                    'pointer-events-none invisible absolute z-50 w-max max-w-64 rounded-md bg-muted px-3 py-2 text-left text-xs leading-5 font-normal whitespace-normal text-muted-foreground opacity-0 shadow-md ring-1 ring-border transition-opacity group-hover/tip:visible group-hover/tip:opacity-100 group-focus-within/tip:visible group-focus-within/tip:opacity-100',
                    side === 'bottom' ? 'top-full mt-2' : 'bottom-full mb-2',
                    align === 'start' ? 'left-0' : align === 'end' ? 'right-0' : 'left-1/2 -translate-x-1/2',
                    // 手机上贴屏幕底部固定一条，避免被窄列 / 卡片边缘裁掉；桌面类名保持不变。
                    'max-sm:fixed max-sm:inset-x-3 max-sm:bottom-3 max-sm:top-auto max-sm:w-auto max-sm:max-w-none max-sm:translate-x-0 max-sm:mt-0'
                )}
            >
                {content}
            </span>
        </span>
    );
}

/**
 * 内联小问号。
 *
 * - 视觉恒为 16px（size-4），手机上**不再**撑成 44px 命中区：内联命中区一放大就会把
 *   `label` 行、页脚、标题行一起顶高，正是要修的那条缺陷。
 * - 交互走项目现成的 Popover：点开 / Esc / 点外面收起（单点触发，不做 hover 受控状态）。
 * - 需要 44px 独立命中区的地方（分区标题右侧的动作位）由调用方套一个 44px 槽位，再用后代
 *   选择器把真实触发器放大，例如：
 *   `<div className="inline-flex size-11 items-center justify-center [&>button]:size-11"><HelpTip … /></div>`
 * - Props 与旧实现逐字一致：`content` / `align`。
 * - 可访问名：`content` 是字符串时就用它（旧测试靠这名字取节点）；是 JSX 时 `aria-label` 会缺失，
 *   回退到 `user.helpLabel`（“帮助说明”）。
 */
export function HelpTip({ content, align }: { content: ReactNode; align?: 'start' | 'end' | 'center' }) {
    const t = useTranslations('user');
    return (
        <Popover>
            <PopoverTrigger asChild>
                <button
                    type="button"
                    data-compact="true"
                    aria-label={typeof content === 'string' ? content : t('helpLabel')}
                    onClick={(e) => e.stopPropagation()}
                    className="inline-flex size-4 shrink-0 cursor-help items-center justify-center rounded text-muted-foreground/60 outline-none transition-colors hover:text-muted-foreground focus-visible:ring-2 focus-visible:ring-border"
                >
                    <CircleHelp className="size-4" aria-hidden />
                </button>
            </PopoverTrigger>
            <PopoverContent
                role="tooltip"
                align={align ?? 'start'}
                className="w-auto max-w-64 p-3 text-xs leading-5 text-muted-foreground"
            >
                {content}
            </PopoverContent>
        </Popover>
    );
}

export function Checkbox({ checked, indeterminate, onChange, label, className }: {
    checked: boolean;
    indeterminate?: boolean;
    onChange: (next: boolean) => void;
    label: string;
    className?: string;
}) {
    const on = checked || indeterminate;
    return (
        <button
            type="button"
            role="checkbox"
            aria-checked={indeterminate ? 'mixed' : checked}
            aria-label={label}
            onClick={(e) => { e.stopPropagation(); onChange(!checked); }}
            className={cn(
                'group/chk inline-flex size-4 shrink-0 items-center justify-center max-md:size-11',
                className
            )}
        >
            {/* 画出来的 16px 小勾选框（非交互装饰）：手机上按钮本体扩到 44x44 真实命中区，图形保持原样。 */}
            <span
                aria-hidden
                className={cn(
                    'inline-flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors group-hover/chk:border-primary/60',
                    on ? 'border-primary bg-primary text-primary-foreground' : 'border-input bg-background'
                )}
            >
                {indeterminate ? <Minus className="size-3" /> : checked ? <Check className="size-3" /> : null}
            </span>
        </button>
    );
}

/** 只画一个勾选框（放在可点的整行按钮里用，避免按钮套按钮）。 */
export function CheckMark({ checked }: { checked: boolean }) {
    return (
        <span aria-hidden className={cn('inline-flex size-4 shrink-0 items-center justify-center rounded-[4px] border', checked ? 'border-primary bg-primary text-primary-foreground' : 'border-input bg-background')}>
            {checked && <Check className="size-3" />}
        </span>
    );
}

export function Seg<T extends string>({ value, options, onChange, className, itemClassName, size = 'md', glide = false }: {
    value: T;
    options: { value: T; label: ReactNode }[];
    onChange: (v: T) => void;
    className?: string;
    itemClassName?: string;
    size?: 'sm' | 'md';
    glide?: boolean;
}) {
    const idx = Math.max(0, options.findIndex((o) => o.value === value));
    return (
        // 手机 / 平板竖屏（<md）：容器 h-auto + p-1，每段自己 min-h-11（44px 真实命中区），容器实际约 52px——
        // 绝不能写成 h-11 容器再留 p-1，那样每段只剩 36px。≥md 容器高度不变（h-8 / h-9），
        // 内边距从任意的 3px 收到 p-1（4px），段高由 30px 变 28px，去掉了非标 3px 间距。
        // glide：等宽分段 + 单一 pill 纯 CSS 变量滑动（--seg-n / --seg-i），零 DOM 测量、零 hook。
        <div
            role="tablist"
            data-slot={glide ? 'seg-glide' : undefined}
            style={glide ? ({ '--seg-n': options.length, '--seg-i': idx } as CSSProperties) : undefined}
            className={cn(
                'h-auto max-w-full min-h-12 flex-nowrap items-center overflow-x-auto overscroll-x-contain rounded-lg bg-muted p-1 text-muted-foreground md:min-h-0',
                glide ? 'inline-grid grid-flow-col auto-cols-fr' : 'inline-flex',
                size === 'sm' ? 'md:h-8' : 'md:h-9',
                className
            )}
        >
            {glide ? <span aria-hidden="true" data-seg-pill="" /> : null}
            {options.map((o) => (
                <button
                    key={o.value}
                    type="button"
                    role="tab"
                    aria-selected={o.value === value}
                    onClick={() => onChange(o.value)}
                    className={cn(
                        'inline-flex min-h-11 shrink-0 items-center justify-center rounded-md px-3 font-medium whitespace-nowrap transition-colors md:h-full md:min-h-0',
                        size === 'sm' ? 'text-xs' : 'text-sm',
                        o.value === value
                            ? (glide ? 'text-foreground' : 'bg-raised text-foreground shadow-raised')
                            : 'hover:text-foreground',
                        itemClassName
                    )}
                >
                    {o.label}
                </button>
            ))}
        </div>
    );
}

export function Bar({ value, tone = 'primary', className }: { value: number; tone?: 'primary' | 'danger' | 'chart3' | 'chart5'; className?: string }) {
    const pct = Math.max(0, Math.min(100, Number.isFinite(value) ? value : 0));
    return (
        <div className={cn('h-2 w-full overflow-hidden rounded-full bg-muted', className)}>
            <i
                className={cn(
                    'block h-full rounded-full',
                    tone === 'danger' ? 'bg-destructive' : tone === 'chart3' ? 'bg-chart-3' : tone === 'chart5' ? 'bg-chart-5' : 'bg-primary'
                )}
                style={{ width: `${pct}%` }}
            />
        </div>
    );
}

type BadgeTone = 'ok' | 'off' | 'warn' | 'bad' | 'pri' | 'outline';

export function Pill({ tone = 'outline', className, children, title }: { tone?: BadgeTone; className?: string; children: ReactNode; title?: string }) {
    return (
        <span
            title={title}
            className={cn(
                'inline-flex max-w-full min-w-0 items-center gap-1 overflow-hidden rounded-full border px-2 py-1 text-xs font-medium whitespace-nowrap',
                tone === 'ok' && 'border-transparent bg-primary/15 text-primary',
                tone === 'off' && 'border-transparent bg-muted text-muted-foreground',
                tone === 'warn' && 'border-transparent bg-amber-500/15 text-amber-700 dark:text-amber-400',
                tone === 'bad' && 'border-transparent bg-destructive/10 text-destructive',
                tone === 'pri' && 'border-transparent bg-primary text-primary-foreground',
                tone === 'outline' && 'border-border text-foreground',
                className
            )}
        >
            {children}
        </span>
    );
}

export const btn = 'inline-flex h-9 items-center gap-2 rounded-xl border border-raised-border bg-raised px-3 text-sm font-medium whitespace-nowrap shadow-raised transition-[color,background-color,border-color,box-shadow,transform] hover:bg-muted active:not-disabled:scale-[0.97] active:duration-75 motion-reduce:active:scale-100 disabled:pointer-events-none disabled:opacity-50 max-md:min-h-11';
export const btnPrimary = 'inline-flex h-9 items-center gap-2 rounded-xl bg-primary px-3 text-sm font-medium whitespace-nowrap text-primary-foreground transition-opacity hover:opacity-90 disabled:pointer-events-none disabled:opacity-50 max-md:min-h-11';
export const btnDanger = 'inline-flex h-9 items-center gap-2 rounded-xl bg-destructive/10 px-3 text-sm font-medium whitespace-nowrap text-destructive transition-colors hover:bg-destructive hover:text-destructive-foreground disabled:pointer-events-none disabled:opacity-50 max-md:min-h-11';
export const iconBtn = 'inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-md:size-11';
export const chip = 'inline-flex h-8 items-center gap-2 rounded-xl border border-dashed border-border bg-background/60 px-3 text-xs font-medium whitespace-nowrap text-muted-foreground transition-colors hover:text-foreground max-md:min-h-11';
export const chipOn = 'border-solid border-primary/40 bg-primary/10 text-primary';
export const label = 'mb-2 flex items-center gap-1 text-xs text-muted-foreground';
/** 表单输入（抽屉 / 周期限制 / 方案主档下拉共用）：<md 时 44px 高，≥md 回到 36px。 */
export const input = 'flex h-9 w-full min-w-0 rounded-xl border border-input bg-background px-3 text-base outline-none focus:border-ring disabled:opacity-60 max-md:min-h-11 sm:text-sm';
