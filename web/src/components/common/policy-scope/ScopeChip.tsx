'use client';

// 范围芯片：整颗就是一个移除按钮（名字/ID 由调用方拼好，这里只管可点与配色）。
// 手机（<640px）走 44px 触控底线（max-sm:min-h-11），不写任何紧凑退出属性；
// 长名字只截断显示、完整值放 title，符号 +/− 来自 tone（不靠颜色猜含义）。

import { X } from 'lucide-react';
import { cn } from '@/lib/utils';

export type ScopeChipProps = {
    label: string;
    tone: 'included' | 'excluded';
    /** 移除按钮的可读名（通常由调用方用「移除 {name}」词条拼好）。 */
    removeLabel: string;
    onRemove: () => void;
    disabled?: boolean;
};

export function ScopeChip({ label, tone, removeLabel, onRemove, disabled }: ScopeChipProps) {
    return (
        <button
            type="button"
            aria-label={removeLabel}
            title={removeLabel}
            onClick={onRemove}
            disabled={disabled}
            className={cn(
                'inline-flex min-h-8 min-w-0 max-w-full items-center gap-1 rounded-full border border-raised-border bg-raised px-2 py-1 text-xs font-medium text-foreground shadow-raised transition-[color,background-color,transform] duration-150 hover:bg-muted active:scale-[0.97] motion-reduce:active:scale-100 focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11 disabled:opacity-50',
                tone === 'excluded' && 'text-amber-700 dark:text-amber-400',
            )}
        >
            <span className={cn('shrink-0 tabular-nums', tone === 'included' ? 'text-primary' : 'text-amber-700 dark:text-amber-400')} aria-hidden="true">{tone === 'included' ? '+' : '−'}</span>
            <span className="min-w-0 truncate" title={label}>{label}</span>
            <X className="size-3 shrink-0 opacity-70" aria-hidden="true" />
        </button>
    );
}
