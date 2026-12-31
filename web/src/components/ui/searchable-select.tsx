'use client';

import * as React from 'react';
import { CheckIcon, ChevronDownIcon, LoaderCircleIcon, SearchIcon } from 'lucide-react';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

export type SearchableSelectOption = {
    value: string;
    label: string;
    keywords?: string;
    group?: string;
    badge?: string | number;
    muted?: boolean;
    disabled?: boolean;
};

export type SearchableSelectProps = {
    id?: string;
    ariaLabel?: string;
    value?: string;
    onValueChange: (value: string) => void;
    options: SearchableSelectOption[];
    placeholder?: string;
    searchPlaceholder?: string;
    emptyText?: string;
    selectedLabel?: string;
    searchQuery?: string;
    onSearchQueryChange?: (query: string) => void;
    remoteSearch?: boolean;
    loading?: boolean;
    footerHint?: string;
    onOpenChange?: (open: boolean) => void;
    allowCustomValue?: boolean;
    customValueLabel?: (query: string) => string;
    searchable?: boolean;
    className?: string;
    contentClassName?: string;
    disabled?: boolean;
    align?: 'start' | 'center' | 'end';
};

function matchOption(option: SearchableSelectOption, terms: string[]) {
    const haystack = `${option.label} ${option.keywords ?? ''}`.toLowerCase();
    return terms.every((term) => haystack.includes(term));
}

/** Searchable, keyboard-accessible single selection, including remote/custom values. */
export function SearchableSelect({
    id,
    ariaLabel,
    value,
    onValueChange,
    options,
    placeholder = '请选择',
    searchPlaceholder = '输入关键词搜索…',
    emptyText = '没有匹配项',
    selectedLabel,
    searchQuery,
    onSearchQueryChange,
    remoteSearch = false,
    loading = false,
    footerHint,
    onOpenChange,
    allowCustomValue = false,
    customValueLabel,
    searchable = true,
    className,
    contentClassName,
    disabled,
    align = 'start',
}: SearchableSelectProps) {
    const [open, setOpen] = React.useState(false);
    const [localQuery, setLocalQuery] = React.useState('');
    const [highlight, setHighlight] = React.useState(-1);
    const triggerRef = React.useRef<HTMLButtonElement>(null);
    const inputRef = React.useRef<HTMLInputElement>(null);
    const listRef = React.useRef<HTMLDivElement>(null);
    const listboxId = React.useId();
    const query = searchQuery ?? localQuery;
    const trimmed = query.trim();
    const selected = options.find((option) => option.value === value);
    const selectedText = selected?.label ?? (allowCustomValue && value ? value : undefined);

    // Map insertion order preserves the first appearance of each group.
    const groups = React.useMemo(() => {
        const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
        const grouped = new Map<string, SearchableSelectOption[]>();
        for (const option of options) {
            const group = option.group ?? '';
            const entries = grouped.get(group) ?? [];
            if (!searchable || remoteSearch || matchOption(option, terms)) entries.push(option);
            grouped.set(group, entries);
        }
        let index = 0;
        return [...grouped].filter(([, entries]) => entries.length > 0).map(([label, entries]) => ({
            label,
            entries: entries.map((option) => ({ option, index: index++ })),
        }));
    }, [options, query, remoteSearch, searchable]);
    const customOption: SearchableSelectOption | undefined = allowCustomValue && trimmed &&
        !options.some((option) => option.value === trimmed)
        ? { value: trimmed, label: customValueLabel?.(trimmed) ?? trimmed }
        : undefined;
    const choices = groups.flatMap((group) => group.entries.map((entry) => entry.option));
    if (customOption) choices.push(customOption);
    const enabledIndexes = choices.flatMap((option, index) => option.disabled ? [] : [index]);
    const initialIndex = customOption ? choices.length - 1 : (enabledIndexes[0] ?? -1);
    const activeIndex = enabledIndexes.includes(highlight) ? highlight : initialIndex;
    const activeId = activeIndex >= 0 ? `${listboxId}-option-${activeIndex}` : undefined;

    const changeQuery = (next: string) => {
        setLocalQuery(next);
        onSearchQueryChange?.(next);
        setHighlight(-1);
    };
    const changeOpen = (next: boolean) => {
        setOpen(next);
        onOpenChange?.(next);
        if (next) {
            setHighlight(customOption ? -1 : choices.findIndex((option) => option.value === value && !option.disabled));
        } else if (query) {
            changeQuery('');
        }
    };
    const commit = (option: SearchableSelectOption) => {
        if (option.disabled) return;
        onValueChange(option.value);
        changeOpen(false);
    };
    const onKeyDown = (event: React.KeyboardEvent<HTMLElement>) => {
        // Do not commit or interrupt the IME candidate selection on Enter.
        if (event.nativeEvent.isComposing || event.keyCode === 229) return;
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault();
            if (enabledIndexes.length > 0) {
                const current = enabledIndexes.indexOf(activeIndex);
                const direction = event.key === 'ArrowDown' ? 1 : -1;
                const next = (current + direction + enabledIndexes.length) % enabledIndexes.length;
                setHighlight(enabledIndexes[next]);
            }
        } else if (event.key === 'Enter') {
            event.preventDefault();
            const option = choices[activeIndex];
            if (option) commit(option);
        } else if (event.key === 'Escape') {
            event.preventDefault();
            event.stopPropagation();
            changeOpen(false);
        }
    };

    React.useEffect(() => {
        if (!open || !activeId) return;
        const node = document.getElementById(activeId);
        node?.scrollIntoView({ block: 'nearest' });
    }, [activeId, open, query]);

    const renderOption = (option: SearchableSelectOption, index: number) => {
        const isSelected = option.value === value;
        return (
            <button
                key={option.value}
                id={`${listboxId}-option-${index}`}
                type="button"
                role="option"
                aria-selected={isSelected}
                aria-disabled={option.disabled || undefined}
                tabIndex={-1}
                disabled={option.disabled}
                onMouseMove={() => { if (!option.disabled) setHighlight(index); }}
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => commit(option)}
                className={cn(
                    'flex w-full min-w-0 max-sm:min-h-11 items-center gap-2 rounded-lg px-2 py-2 text-left text-sm transition-colors',
                    index === activeIndex ? 'bg-accent text-accent-foreground' : 'text-foreground',
                    isSelected && 'font-medium',
                    option.muted && index !== activeIndex && 'text-muted-foreground',
                    option.disabled && 'cursor-not-allowed opacity-50'
                )}
            >
                <span className="min-w-0 truncate">{option.label}</span>
                <span className="ml-auto flex shrink-0 items-center gap-2">
                    {option.badge !== undefined && (
                        <span className="rounded-full bg-muted px-2 py-1 tabular-nums text-[11px] text-muted-foreground">{option.badge}</span>
                    )}
                    {isSelected && <CheckIcon className={cn('size-4', index === activeIndex ? 'text-accent-foreground' : 'text-primary')} aria-hidden="true" />}
                    {isSelected && selectedLabel && <span className="sr-only">{selectedLabel}</span>}
                </span>
            </button>
        );
    };

    return (
        <Popover open={open} onOpenChange={changeOpen}>
            <PopoverTrigger asChild>
                <button
                    ref={triggerRef}
                    id={id}
                    type="button"
                    role="combobox"
                    aria-label={ariaLabel}
                    aria-expanded={open}
                    aria-controls={listboxId}
                    aria-haspopup="listbox"
                    disabled={disabled}
                    onKeyDown={(event) => {
                        if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
                        event.preventDefault();
                        if (open) onKeyDown(event);
                        else {
                            changeOpen(true);
                            setHighlight(event.key === 'ArrowUp' ? (enabledIndexes.at(-1) ?? -1) : (enabledIndexes[0] ?? -1));
                        }
                    }}
                    className={cn(
                        'flex h-9 max-sm:min-h-11 min-w-0 max-w-full items-center justify-between gap-2 rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none transition-[color,box-shadow] focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50',
                        className
                    )}
                >
                    <span className={cn('min-w-0 truncate text-left', selectedText === undefined && 'text-muted-foreground')}>
                        {selectedText ?? placeholder}
                    </span>
                    <ChevronDownIcon className="size-4 shrink-0 opacity-50" aria-hidden="true" />
                </button>
            </PopoverTrigger>
            <PopoverContent
                align={align}
                sideOffset={6}
                onOpenAutoFocus={(event) => {
                    event.preventDefault();
                    (searchable ? inputRef.current : listRef.current)?.focus();
                }}
                onCloseAutoFocus={(event) => {
                    event.preventDefault();
                    triggerRef.current?.focus();
                }}
                className={cn(
                    'z-50 flex max-h-[var(--radix-popover-content-available-height)] w-[var(--radix-popover-trigger-width)] max-w-[calc(100vw-1rem)] flex-col overflow-hidden rounded-xl border border-border/60 bg-popover p-0 shadow-md',
                    contentClassName
                )}
            >
                {searchable && (
                    <div className="flex shrink-0 items-center gap-2 border-b border-border/60 px-3">
                        <SearchIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                        <input
                            ref={inputRef}
                            value={query}
                            onChange={(event) => changeQuery(event.target.value)}
                            onKeyDown={onKeyDown}
                            role="combobox"
                            aria-label={ariaLabel ? `${ariaLabel}: ${searchPlaceholder}` : searchPlaceholder}
                            aria-autocomplete="list"
                            aria-expanded={open}
                            aria-controls={listboxId}
                            aria-activedescendant={activeId}
                            placeholder={searchPlaceholder}
                            className="h-10 max-sm:min-h-11 w-full min-w-0 bg-transparent text-base outline-none placeholder:text-muted-foreground sm:h-9 sm:text-sm"
                        />
                    </div>
                )}
                <div
                    ref={listRef}
                    id={listboxId}
                    role="listbox"
                    aria-label={ariaLabel ?? placeholder}
                    aria-busy={loading}
                    aria-activedescendant={!searchable ? activeId : undefined}
                    tabIndex={-1}
                    onKeyDown={!searchable ? onKeyDown : undefined}
                    className="min-h-0 max-h-[50vh] flex-1 overflow-y-auto overscroll-contain p-1 outline-none sm:max-h-64"
                >
                    {groups.map((group) => (
                        <div key={group.label} role="group" aria-label={group.label || undefined}>
                            {group.label && <div className="text-[11px] font-medium text-muted-foreground px-2 pt-2 pb-1">{group.label}</div>}
                            {group.entries.map(({ option, index }) => renderOption(option, index))}
                        </div>
                    ))}
                    {customOption && renderOption(customOption, choices.length - 1)}
                </div>
                {choices.length === 0 && !loading && (
                    <div role="status" aria-live="polite" className="px-3 py-6 text-center text-sm text-muted-foreground">{emptyText}</div>
                )}
                {(loading || footerHint) && (
                    <div className="flex shrink-0 items-center gap-2 border-t border-border/60 px-3 py-2 text-xs text-muted-foreground" aria-live="polite">
                        {loading && <LoaderCircleIcon className="size-4 shrink-0 animate-spin" aria-hidden="true" />}
                        {footerHint}
                    </div>
                )}
            </PopoverContent>
        </Popover>
    );
}
