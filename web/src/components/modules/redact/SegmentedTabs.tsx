'use client';

/** 脱敏页共用分段：等宽 tab + 单一 pill（data-slot="seg-glide"，纯 CSS 变量滑动，不量 DOM）。 */
import type { CSSProperties } from 'react';
import { cn } from '@/lib/utils';

export interface SegmentOption<T extends string | number> {
    value: T;
    label: string;
}

export function SegmentedTabs<T extends string | number>({ value, options, onChange, ariaLabel, disabled, className }: {
    value: T;
    options: SegmentOption<T>[];
    onChange: (value: T) => void;
    ariaLabel: string;
    disabled?: boolean;
    className?: string;
}) {
    const index = options.findIndex((option) => option.value === value);
    return (
        <div
            role="tablist"
            aria-label={ariaLabel}
            data-slot="seg-glide"
            style={{ '--seg-n': options.length, '--seg-i': index, '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
            className={cn('inline-grid w-full min-w-0 grid-flow-col auto-cols-fr items-center rounded-xl bg-muted p-0.5', className)}
        >
            {index >= 0 ? <span aria-hidden="true" data-seg-pill="" /> : null}
            {options.map((option) => (
                <button
                    key={String(option.value)}
                    type="button"
                    role="tab"
                    aria-selected={option.value === value}
                    disabled={disabled}
                    onClick={() => onChange(option.value)}
                    className={cn(
                        'min-w-0 truncate whitespace-nowrap rounded-[10px] px-2 py-1.5 text-xs font-medium transition-colors max-md:min-h-11 disabled:cursor-not-allowed disabled:opacity-60',
                        option.value === value ? 'text-foreground' : 'text-muted-foreground hover:text-foreground',
                    )}
                >
                    {option.label}
                </button>
            ))}
        </div>
    );
}
