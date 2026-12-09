'use client';

import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { Check, ChevronDown, Search, X } from 'lucide-react';
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

export type MultiPickerOption = {
    value: string;
    label: string;
    /** 搜索时额外匹配的文字（渠道名、编号）。 */
    keywords?: string;
    /** 第二行小字（例如所属渠道）。 */
    hint?: string;
};

/**
 * 多选下拉：搜索 + 勾选。检测页选模型、鹈鹕测试选「渠道 · 模型」都用它。
 *
 * 不会自己清空选择：选中的值不在 options 里（换了渠道）由调用方负责收拾。
 *
 * 手机（<640）用底部抽屉、桌面用 Popover：抽屉才有地方放搜索框 + 长列表，
 * 也不会被窄触发器挤成一条缝。两者共用一个触发器，首屏（SSR 快照=桌面）
 * 关闭状态长得一模一样，不会水合后跳一下。
 */

/** 手机断点：与 globals.css 的 <40rem 触控底线同一条线（640 以下）。 */
const MOBILE_QUERY = '(max-width: 639px)';

function subscribeMobile(onChange: () => void): () => void {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {};
    const media = window.matchMedia(MOBILE_QUERY);
    // 老 WebKit 只有 addListener/removeListener。
    if (typeof media.addEventListener === 'function') {
        media.addEventListener('change', onChange);
        return () => media.removeEventListener('change', onChange);
    }
    media.addListener(onChange);
    return () => media.removeListener(onChange);
}

function mobileSnapshot(): boolean {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
    return window.matchMedia(MOBILE_QUERY).matches;
}

/** 没有 window 时一律当桌面：服务端与水合首帧给出同一棵树。 */
function serverMobileSnapshot(): boolean {
    return false;
}

type SheetStyle = { height: string; maxHeight: string; bottom: string } | undefined;

/**
 * 手机软键盘：WebKit 弹出键盘时 100dvh 不变，只有 visualViewport 变矮。
 * 打开期间跟着 visualViewport 的 resize/scroll 把抽屉压到真实可用高度，
 * 键盘一收就跟着长回去。清理时只摘监听，不卸载内容——搜索框和已敲的字都还在。
 */
function useSheetViewport(active: boolean): SheetStyle {
    const [style, setStyle] = useState<SheetStyle>(undefined);
    useEffect(() => {
        if (!active || typeof window === 'undefined') return;
        const viewport = window.visualViewport;
        if (!viewport) return;
        const apply = () => {
            const layout = window.innerHeight || 0;
            const available = Math.max(0, Math.round(viewport.height));
            // 常规状态下保持 85dvh 的手感；键盘弹出后按可视高度收。
            const capped = Math.max(0, Math.round(Math.min(available, layout * 0.85)));
            // 键盘盖住的高度：布局视口里被键盘和滚动偏移吃掉的那一段。
            const covered = Math.max(0, Math.round(layout - available - viewport.offsetTop));
            setStyle({ height: `${capped}px`, maxHeight: `${capped}px`, bottom: `${covered}px` });
        };
        apply();
        viewport.addEventListener('resize', apply);
        viewport.addEventListener('scroll', apply);
        window.addEventListener('resize', apply);
        return () => {
            viewport.removeEventListener('resize', apply);
            viewport.removeEventListener('scroll', apply);
            window.removeEventListener('resize', apply);
        };
    }, [active]);
    return style;
}

export function MultiPicker({
    value,
    onChange,
    options,
    placeholder = '请选择',
    summary,
    searchPlaceholder = '搜索…',
    emptyText = '没有匹配项',
    className,
    disabled,
    max,
    ariaLabel,
}: {
    value: string[];
    onChange: (next: string[]) => void;
    options: MultiPickerOption[];
    placeholder?: string;
    /** 触发按钮上的字；不给就显示「第一个 +N」。 */
    summary?: string;
    searchPlaceholder?: string;
    emptyText?: string;
    className?: string;
    disabled?: boolean;
    /** 最多选几个（超出的勾不上）。 */
    max?: number;
    ariaLabel?: string;
}) {
    const mobile = useSyncExternalStore(subscribeMobile, mobileSnapshot, serverMobileSnapshot);
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const inputRef = useRef<HTMLInputElement>(null);
    const titleRef = useRef<HTMLHeadingElement>(null);
    const sheetStyle = useSheetViewport(open && mobile);
    const chosen = new Set(value);
    const filtered = useMemo(() => {
        const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
        if (terms.length === 0) return options;
        return options.filter((option) => {
            const hay = `${option.label} ${option.keywords ?? ''} ${option.hint ?? ''}`.toLowerCase();
            return terms.every((term) => hay.includes(term));
        });
    }, [options, query]);

    const firstLabel = options.find((option) => option.value === value[0])?.label ?? value[0];
    const label = summary ?? (value.length === 0 ? placeholder : value.length === 1 ? firstLabel : `${firstLabel} +${value.length - 1}`);
    const full = typeof max === 'number' && value.length >= max;
    const countText = `已选 ${value.length}${typeof max === 'number' ? ` / 最多 ${max}` : ''}`;
    const titleText = ariaLabel ?? '选择模型';

    const toggle = (option: MultiPickerOption) => {
        if (chosen.has(option.value)) onChange(value.filter((item) => item !== option.value));
        else if (!full) onChange([...value, option.value]);
    };
    const changeOpen = (next: boolean) => {
        setOpen(next);
        if (!next) setQuery('');
    };

    const trigger = (
        <button
            type="button"
            disabled={disabled}
            aria-label={ariaLabel}
            aria-expanded={open}
            className={cn(
                'flex h-10 w-full min-w-0 max-w-full items-center justify-between gap-2 rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 max-sm:min-h-11',
                className,
            )}
        >
            <span className={cn('min-w-0 flex-1 truncate text-left', value.length === 0 && 'text-muted-foreground')}>{label}</span>
            <ChevronDown className="size-4 shrink-0 opacity-50" />
        </button>
    );

    const searchRow = (sheet: boolean) => (
        <div className={cn('flex shrink-0 items-center gap-2 border-b border-border/60', sheet ? 'px-4' : 'px-3')}>
            <Search className="size-4 shrink-0 text-muted-foreground" />
            <input
                ref={inputRef}
                type="search"
                value={query}
                autoComplete="off"
                enterKeyHint="search"
                onChange={(event) => setQuery(event.target.value)}
                placeholder={searchPlaceholder}
                aria-label={`${titleText}：${searchPlaceholder}`}
                className={cn(
                    'w-full min-w-0 bg-transparent text-base outline-none placeholder:text-muted-foreground',
                    '[&::-webkit-search-cancel-button]:appearance-none [&::-webkit-search-decoration]:appearance-none',
                    sheet ? 'h-11' : 'h-10 sm:h-9 sm:text-sm',
                )}
            />
            {query !== '' && (
                <button
                    type="button"
                    aria-label="清空搜索"
                    onClick={() => {
                        // 只清字、不换节点：输入框留在原地，光标还在里面，可以接着打。
                        setQuery('');
                        inputRef.current?.focus();
                    }}
                    className={cn(
                        'flex shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-muted hover:text-foreground',
                        sheet ? 'size-11' : 'size-8',
                    )}
                >
                    <X className="size-4" />
                </button>
            )}
        </div>
    );

    const countRow = (sheet: boolean) => (
        <div
            className={cn(
                'flex shrink-0 items-center justify-between gap-2 border-b border-border/60 text-[11px] text-muted-foreground',
                sheet ? 'px-4 py-2' : 'px-3 py-1.5',
            )}
        >
            <span className="min-w-0 truncate tabular-nums">{countText}</span>
            {value.length > 0 && (
                <button
                    type="button"
                    data-compact={sheet ? undefined : 'true'}
                    onClick={() => onChange([])}
                    className={cn('shrink-0 text-primary hover:underline', sheet && 'inline-flex min-h-11 items-center px-1')}
                >
                    全不选
                </button>
            )}
        </div>
    );

    const listBody = (sheet: boolean) => (
        <div
            className={cn(
                'min-h-0 flex-1 overflow-y-auto overscroll-contain [-webkit-overflow-scrolling:touch]',
                sheet ? 'p-2' : 'p-1',
            )}
        >
            {filtered.length === 0 ? (
                <div className="px-3 py-6 text-center text-sm text-muted-foreground">{emptyText}</div>
            ) : (
                filtered.map((option) => {
                    const on = chosen.has(option.value);
                    const blocked = !on && full;
                    return (
                        <button
                            key={option.value}
                            type="button"
                            role="checkbox"
                            aria-checked={on}
                            disabled={blocked}
                            // 只拦鼠标按下：它会把焦点从搜索框抢走，连续勾选就得反复点回输入框。
                            // 触摸滚动和键盘 Tab 都不走 mousedown，别把它们一起挡了。
                            onMouseDown={(event) => event.preventDefault()}
                            onClick={() => toggle(option)}
                            className={cn(
                                'flex w-full min-w-0 max-w-full items-center gap-2 rounded-lg px-2 py-2 text-left text-sm hover:bg-accent max-sm:min-h-11',
                                blocked && 'opacity-40',
                            )}
                        >
                            <span
                                className={cn(
                                    'flex size-4 shrink-0 items-center justify-center rounded border',
                                    on ? 'border-primary bg-primary text-primary-foreground' : 'border-border',
                                )}
                            >
                                {on && <Check className="size-3" />}
                            </span>
                            <span className="min-w-0 flex-1">
                                {/* 真实模型名不缩写：长名字换行显示全称。 */}
                                <span className="block min-w-0 break-all">{option.label}</span>
                                {option.hint && <span className="block min-w-0 break-all text-[11px] text-muted-foreground">{option.hint}</span>}
                            </span>
                        </button>
                    );
                })
            )}
        </div>
    );

    if (mobile) {
        return (
            <Dialog open={open} onOpenChange={changeOpen}>
                <DialogTrigger asChild>{trigger}</DialogTrigger>
                <DialogContent
                    showCloseButton={false}
                    style={sheetStyle}
                    onOpenAutoFocus={(event) => {
                        // 手机不抢输入框：一开抽屉就弹软键盘会把列表挤成一条缝。
                        // 焦点落在标题上（可聚焦但不是输入），键盘不起来。
                        event.preventDefault();
                        titleRef.current?.focus();
                    }}
                    className={cn(
                        // 底部抽屉：贴底、只圆上方两角、定高可滚。inset-x-0 / top-auto /
                        // translate-* / rounded-none 是覆盖 DialogContent 默认居中定位的那一段。
                        'inset-x-0 left-0 right-0 bottom-0 top-auto translate-x-0 translate-y-0 w-full max-w-full',
                        'rounded-none rounded-t-2xl rounded-b-none h-[85dvh] max-h-[85dvh] flex flex-col gap-0 overflow-hidden',
                        'p-0 pb-[max(0.75rem,env(safe-area-inset-bottom))]',
                        'data-[state=open]:zoom-in-100 data-[state=closed]:zoom-out-100',
                        'data-[state=open]:slide-in-from-bottom-2 data-[state=closed]:slide-out-to-bottom-2',
                    )}
                >
                    <div className="flex shrink-0 items-center gap-2 border-b border-border/60 px-4 py-2">
                        <DialogTitle ref={titleRef} tabIndex={-1} className="min-w-0 flex-1 truncate text-base font-semibold outline-none">
                            {titleText}
                        </DialogTitle>
                        {value.length > 0 && (
                            <button
                                type="button"
                                onClick={() => onChange([])}
                                className="inline-flex min-h-11 shrink-0 items-center px-1 text-[11px] text-primary hover:underline"
                            >
                                全不选
                            </button>
                        )}
                        <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{countText}</span>
                        <button
                            type="button"
                            aria-label="关闭"
                            onClick={() => changeOpen(false)}
                            className="flex size-11 shrink-0 items-center justify-center rounded-lg text-muted-foreground hover:bg-muted"
                        >
                            <X className="size-4" />
                        </button>
                    </div>
                    <DialogDescription className="sr-only">{countText}</DialogDescription>
                    {searchRow(true)}
                    {listBody(true)}
                    <div className="shrink-0 border-t border-border/60 px-4 pt-2">
                        <button
                            type="button"
                            onClick={() => changeOpen(false)}
                            className="h-11 w-full rounded-xl bg-primary text-base font-semibold text-primary-foreground"
                        >
                            {`完成（已选 ${value.length} 项）`}
                        </button>
                    </div>
                </DialogContent>
            </Dialog>
        );
    }

    return (
        <Popover open={open} onOpenChange={changeOpen}>
            <PopoverTrigger asChild>{trigger}</PopoverTrigger>
            <PopoverContent
                align="start"
                sideOffset={6}
                collisionPadding={8}
                onOpenAutoFocus={(event) => {
                    event.preventDefault();
                    inputRef.current?.focus();
                }}
                className={cn(
                    'flex flex-col gap-0 overflow-hidden rounded-xl border border-border/60 bg-popover p-0 shadow-xl',
                    'max-h-[min(24rem,var(--radix-popover-content-available-height))]',
                    'w-[min(max(var(--radix-popover-trigger-width),18rem),calc(100vw-1rem))] max-w-[calc(100vw-1rem)]',
                )}
            >
                {searchRow(false)}
                {countRow(false)}
                {listBody(false)}
            </PopoverContent>
        </Popover>
    );
}
