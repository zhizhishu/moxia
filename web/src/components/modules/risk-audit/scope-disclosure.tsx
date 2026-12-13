'use client';

// 总览卡的范围触发器 + 结构化芯片（全页唯一的交互点都收在这个文件里，总览本身保持无 hook）。
//
// 两层结构：
//   - 触发器：纯白胶囊 `自定义范围 · 已选 4 个 ⌄`，有排除才追加琥珀 `−N`；没有芯片时退化成不可点的静态标签。
//   - 面板：放在状态行**外面**（否则收起时 flex 的 row-gap 会多出 8px），0fr→1fr 连续高度，芯片 30ms 错峰入场。

import { Children, useId, useState, type CSSProperties, type ReactNode } from 'react';
import { ChevronDown } from 'lucide-react';
import { cn } from '@/lib/utils';

import type { ScopeRefPart } from './scope-draft';

/**
 * 显隐两态的范围触发器。`leading` 是状态胶囊（原样放第一行最前），`children` 是 ScopeTag 列表。
 * 计数与排除数只是标签，不是 Pill：总览测试靠 Pill 文本断言线上状态，这里一颗都不能混进去。
 */
export function ScopeDisclosure({ leading, label, count, excluded = 0, excludedLabel, children }: {
    leading: ReactNode;
    /** 「自定义范围」/「全站生效」。 */
    label: string;
    /** 「已选 4 个」；只有自定义范围时传。 */
    count?: string;
    /** 排除项数：>0 才显示琥珀 −N，=0 绝不显示（不标「排除：无」）。 */
    excluded?: number;
    /** 「已排除」：给 title 与 sr-only。 */
    excludedLabel?: string;
    children?: ReactNode;
}) {
    const [open, setOpen] = useState(false);
    const panelId = useId();
    const expandable = Children.toArray(children).length > 0;
    const signals = (
        <span className="inline-flex min-w-0 flex-wrap items-center gap-1 [overflow-wrap:anywhere]">
            <span>{label}</span>
            {count ? (
                <span className="font-normal tabular-nums text-muted-foreground">
                    <span aria-hidden="true">· </span>{count}
                </span>
            ) : null}
            {excluded > 0 ? (
                <span title={excludedLabel} className="inline-flex h-4 items-center rounded-full bg-amber-500/15 px-1 text-[11px] font-normal tabular-nums text-amber-700 dark:text-amber-400">
                    −{excluded}
                    <span className="sr-only"> {excludedLabel}</span>
                </span>
            ) : null}
        </span>
    );
    return (
        <div className="min-w-0">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
                {leading}
                {expandable ? (
                    <button
                        type="button"
                        aria-expanded={open}
                        aria-controls={panelId}
                        onClick={() => setOpen((current) => !current)}
                        className="inline-grid min-w-0 max-w-full grid-cols-[minmax(0,1fr)_auto] items-center gap-1 rounded-full border border-raised-border bg-raised py-1 pl-3 pr-2 text-left text-xs font-medium leading-4 text-foreground shadow-raised transition-transform duration-75 max-sm:min-h-11 max-sm:min-w-11 active:scale-[0.97] motion-reduce:active:scale-100"
                    >
                        {signals}
                        <ChevronDown
                            aria-hidden="true"
                            className={cn(
                                'size-3.5 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none',
                                open ? 'rotate-180 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                            )}
                        />
                    </button>
                ) : (
                    <span className="inline-flex min-w-0 max-w-full items-center rounded-full border border-raised-border bg-raised px-3 py-1 text-xs font-medium leading-4 text-foreground shadow-raised">
                        {signals}
                    </span>
                )}
            </div>
            {expandable ? (
                <div
                    id={panelId}
                    data-open={open ? 'true' : 'false'}
                    className="group/scope grid min-w-0 grid-cols-1 grid-rows-[0fr] transition-[grid-template-rows] duration-[180ms] ease-exit data-[open=true]:grid-rows-[1fr] data-[open=true]:duration-[280ms] data-[open=true]:ease-enter motion-reduce:transition-none"
                >
                    <div className="min-h-0 min-w-0 overflow-hidden" inert={!open}>
                        <div aria-hidden="true" className="flex min-w-0 flex-wrap gap-2 px-px pb-1 pt-3">{children}</div>
                    </div>
                </div>
            ) : null}
        </div>
    );
}

/**
 * 一枚范围芯片（纯组件、无 hook）：`方案 #3 Pro 方案`，combo 用 `→` 连两段。
 * 排除芯片加琥珀 ring，并在第一段类型前打 `−`；名字查不到就不渲染名字段（不编名字）。
 */
export function ScopeTag({ index, tone, parts }: { index: number; tone: 'include' | 'exclude'; parts: ScopeRefPart[] }) {
    return (
        <span
            data-slot="scope-tag"
            style={{ '--scope-delay': `${Math.min(index, 5) * 30 + 40}ms` } as CSSProperties}
            className={cn(
                'inline-flex min-h-7 min-w-0 max-w-full flex-wrap items-center gap-1 rounded-2xl bg-raised px-3 py-1 text-xs shadow-raised -translate-y-1 opacity-0 transition-[opacity,translate] duration-150 ease-exit group-data-[open=true]/scope:translate-y-0 group-data-[open=true]/scope:opacity-100 group-data-[open=true]/scope:duration-[240ms] group-data-[open=true]/scope:ease-enter group-data-[open=true]/scope:[transition-delay:var(--scope-delay)] motion-reduce:translate-y-0 motion-reduce:transition-opacity',
                tone === 'exclude' && 'ring-1 ring-amber-500/40',
            )}
        >
            {parts.map((part, i) => (
                <span key={i} className="inline-flex min-w-0 max-w-full items-center gap-1">
                    {i > 0 ? <span aria-hidden="true" className="shrink-0 text-muted-foreground">→</span> : null}
                    <span className="shrink-0 text-[11px] text-muted-foreground">{tone === 'exclude' && i === 0 ? '−' : ''}{part.kind}</span>
                    <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{part.id}</span>
                    {part.name ? (
                        <span title={part.name} className={cn('min-w-0 truncate font-medium', tone === 'exclude' && 'text-amber-700 dark:text-amber-400')}>{part.name}</span>
                    ) : null}
                </span>
            ))}
        </span>
    );
}
