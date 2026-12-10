'use client';

import { useMemo, useRef, useState } from 'react';
import { CheckIcon, ChevronDownIcon, SearchIcon, XIcon } from 'lucide-react';
import { useLocale, useTranslations } from 'next-intl';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';
import { normalizePresetLocale } from './rule-presets';

// 风控审查「指定渠道」的多选控件：Popover + 内联搜索 + 整行复选。
// 触发按钮只显示「选了 N 个」；搜索按 id/名称/模型匹配；手机（<768px）触发按钮、
// 列表行与页脚动作都保持 ≥44px 命中区，列表按 Popover 可用高度滚动。

export type ChannelMultiSelectOption = {
    value: string;
    label: string;
    /** 额外搜索词（id / 模型名等）。 */
    keywords?: string;
};

export type ChannelMultiSelectProps = {
    value: string[]; onChange: (next: string[]) => void; options: ChannelMultiSelectOption[];
    placeholder: string; searchPlaceholder: string; emptyText: string;
    /** 触发按钮上的「已选 N 个」文案。 */
    summary: (count: number) => string;
    /** 选择器自身名字（方案 / 渠道 / …），aria-label 跟对象走。 */
    ariaLabel: string;
    className?: string; disabled?: boolean;
};

type LocalCopy = { clearSearch: string; selectAll: string };

const LOCAL_COPY: Record<'zh_hans' | 'zh_hant' | 'en', LocalCopy> = {
    zh_hans: { clearSearch: '清空搜索', selectAll: '全选筛选结果' },
    zh_hant: { clearSearch: '清除搜尋', selectAll: '全選篩選結果' },
    en: { clearSearch: 'Clear search', selectAll: 'Select all filtered' },
};

function matchOption(option: ChannelMultiSelectOption, terms: string[]) {
    if (terms.length === 0) return true;
    const haystack = `${option.label} ${option.keywords ?? ''}`.toLowerCase();
    return terms.every((term) => haystack.includes(term));
}

export function ChannelMultiSelect({
    value, onChange, options, placeholder, searchPlaceholder, emptyText, summary, ariaLabel, className, disabled,
}: ChannelMultiSelectProps) {
    // 命名空间用 riskAudit 根：清空按钮的文案是 riskAudit.channelsClear（与它服务的对象同一层）。
    const t = useTranslations('riskAudit');
    const locale = useLocale();
    const copy = LOCAL_COPY[normalizePresetLocale(locale)];
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const inputRef = useRef<HTMLInputElement>(null);
    const selected = useMemo(() => new Set(value), [value]);
    const filtered = useMemo(() => {
        const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
        return options.filter((option) => matchOption(option, terms));
    }, [options, query]);

    const toggle = (option: string) => {
        if (selected.has(option)) {
            onChange(value.filter((item) => item !== option));
            return;
        }
        // 保持渠道 ID 数值升序：存回设置后的 JSON 稳定，人肉看 diff 不乱序。
        onChange([...value, option].sort((a, b) => Number(a) - Number(b)));
    };

    // 只补未选的筛选命中项：筛选外的既有选择原样保留，去重后仍按 ID 升序写回。
    const selectAllFiltered = () => {
        const seen = new Set(value);
        const next = [...value];
        for (const option of filtered) {
            if (!seen.has(option.value)) {
                seen.add(option.value);
                next.push(option.value);
            }
        }
        onChange(next.sort((a, b) => Number(a) - Number(b)));
    };
    const hasUnselected = filtered.some((option) => !selected.has(option.value));
    const label = value.length > 0 ? summary(value.length) : placeholder;

    return (
        <Popover open={open} onOpenChange={(next) => { setOpen(next); if (!next) setQuery(''); }}>
            <PopoverTrigger asChild>
                <button
                    type="button"
                    disabled={disabled}
                    aria-label={ariaLabel}
                    className={cn(
                        'flex h-9 min-w-0 items-center justify-between gap-2 rounded-xl border border-input bg-background px-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 max-sm:min-h-11',
                        value.length === 0 && 'text-muted-foreground',
                        className,
                    )}
                >
                    <span className="truncate">{label}</span>
                    <ChevronDownIcon className="size-3.5 shrink-0 opacity-60" />
                </button>
            </PopoverTrigger>
            <PopoverContent
                align="start"
                className="flex max-h-[var(--radix-popover-content-available-height)] w-[var(--radix-popover-trigger-width)] min-w-[min(18rem,calc(100vw-2rem))] max-w-[calc(100vw-1rem)] flex-col overflow-hidden rounded-xl border border-border/70 bg-popover p-0 shadow-md"
            >
                <div className="flex shrink-0 items-center gap-2 border-b border-border/70 px-2 py-2">
                    <SearchIcon className="size-3.5 shrink-0 text-muted-foreground" />
                    <input
                        ref={inputRef}
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                        placeholder={searchPlaceholder}
                        aria-label={searchPlaceholder}
                        className="h-7 min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground sm:text-xs"
                    />
                    {query ? (
                        <button type="button" aria-label={copy.clearSearch} title={copy.clearSearch}
                            onMouseDown={(event) => event.preventDefault()}
                            onClick={() => { setQuery(''); inputRef.current?.focus(); }}
                            className="inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground transition-colors hover:text-foreground max-sm:size-11">
                            <XIcon className="size-3.5" aria-hidden="true" />
                        </button>
                    ) : null}
                </div>
                <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-2">
                    {filtered.length === 0 ? (
                        <p className="px-2 py-6 text-center text-xs text-muted-foreground">{emptyText}</p>
                    ) : filtered.map((option) => {
                        const checked = selected.has(option.value);
                        return (
                            <button key={option.value} type="button" role="checkbox" aria-checked={checked}
                                onClick={() => toggle(option.value)} title={option.label}
                                className={cn(
                                    'flex min-h-8 w-full min-w-0 items-center gap-2 rounded-lg px-2 py-2 text-left text-xs text-foreground transition-colors hover:bg-muted/60 max-sm:min-h-11',
                                    checked && 'bg-primary/[0.06]',
                                )}>
                                <span aria-hidden="true" className={cn(
                                    'inline-flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors',
                                    checked ? 'border-primary bg-primary text-primary-foreground' : 'border-input bg-background',
                                )}>
                                    {checked ? <CheckIcon className="size-3" /> : null}
                                </span>
                                <span className="min-w-0 flex-1 truncate" title={option.label}>{option.label}</span>
                            </button>
                        );
                    })}
                </div>
                <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-border/70 px-2 py-2 text-[11px] text-muted-foreground">
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <button type="button" disabled={!hasUnselected} onClick={selectAllFiltered}
                            className="text-left text-primary hover:underline disabled:opacity-40 disabled:no-underline max-sm:min-h-11">
                            {copy.selectAll}
                        </button>
                        <span className="truncate">{summary(value.length)}</span>
                    </div>
                    <button type="button" disabled={value.length === 0} onClick={() => onChange([])}
                        className="shrink-0 text-primary hover:underline disabled:opacity-40 disabled:no-underline max-sm:min-h-11">
                        {t('channelsClear')}
                    </button>
                </div>
            </PopoverContent>
        </Popover>
    );
}
