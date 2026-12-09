'use client';

import { useMemo, useState } from 'react';
import { ChevronDownIcon, SearchIcon } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Checkbox } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';

// 风控审查「指定渠道」的多选控件（next-1129b 第 6 件）。
//
// 为什么在模块内自建：ui/searchable-select 是单选控件（value: string），而这一档要求的
// 是「渠道多选」。改公共控件会影响其它页面的既有交互，所以这里照它的外观/行为习惯做一个
// 只服务审查页的多选版本（Popover + 内联搜索 + 复选框），并复用同一个 Checkbox 视觉。
//
// 交互口径：
//   - 触发按钮显示「选了 N 个」或占位文案，不把长列表塞进设置条；
//   - 搜索框按 id/名称/模型匹配，与决策渠道选择器的关键词口径一致；
//   - 手机（<768px）触发按钮整行、命中区 ≥44px，列表可滚动。

export type ChannelMultiSelectOption = {
    value: string;
    label: string;
    /** 额外搜索词（id / 模型名等）。 */
    keywords?: string;
};

export type ChannelMultiSelectProps = {
    /** 已选中的渠道 ID（字符串形式，与 option.value 一致）。 */
    value: string[];
    onChange: (next: string[]) => void;
    options: ChannelMultiSelectOption[];
    placeholder: string;
    searchPlaceholder: string;
    emptyText: string;
    /** 触发按钮上的「已选 N 个」文案。 */
    summary: (count: number) => string;
    /** 选择器自身名字（方案 / 渠道 / …）：aria-label 跟对象走，不能一律读成「渠道」。 */
    ariaLabel: string;
    className?: string;
    disabled?: boolean;
};

function matchOption(option: ChannelMultiSelectOption, terms: string[]) {
    if (terms.length === 0) return true;
    const haystack = `${option.label} ${option.keywords ?? ''}`.toLowerCase();
    return terms.every((term) => haystack.includes(term));
}

export function ChannelMultiSelect({
    value,
    onChange,
    options,
    placeholder,
    searchPlaceholder,
    emptyText,
    summary,
    ariaLabel,
    className,
    disabled,
}: ChannelMultiSelectProps) {
    // 命名空间用 riskAudit 根：清空按钮的文案是 riskAudit.channelsClear（与它服务的对象同一层）。
    const t = useTranslations('riskAudit');
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');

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
        const next = [...value, option].sort((a, b) => Number(a) - Number(b));
        onChange(next);
    };

    const label = value.length > 0 ? summary(value.length) : placeholder;

    return (
        <Popover
            open={open}
            onOpenChange={(next) => {
                setOpen(next);
                if (!next) setQuery('');
            }}
        >
            <PopoverTrigger asChild>
                <button
                    type="button"
                    disabled={disabled}
                    aria-label={ariaLabel}
                    className={cn(
                        'flex h-8 min-w-0 items-center justify-between gap-2 rounded-lg border border-input bg-background px-2 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 max-sm:h-11',
                        value.length === 0 && 'text-muted-foreground',
                        className,
                    )}
                >
                    <span className="truncate">{label}</span>
                    <ChevronDownIcon className="size-3.5 shrink-0 opacity-60" />
                </button>
            </PopoverTrigger>
            <PopoverContent align="start" className="w-[min(20rem,calc(100vw-2rem))] p-0">
                <div className="flex items-center gap-2 border-b border-border/70 px-2 py-2">
                    <SearchIcon className="size-3.5 shrink-0 text-muted-foreground" />
                    <input
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                        placeholder={searchPlaceholder}
                        aria-label={searchPlaceholder}
                        className="h-7 min-w-0 flex-1 bg-transparent text-xs outline-none placeholder:text-muted-foreground"
                    />
                </div>
                <div className="max-h-64 overflow-y-auto overscroll-contain p-2">
                    {filtered.length === 0 ? (
                        <p className="px-2 py-6 text-center text-xs text-muted-foreground">{emptyText}</p>
                    ) : (
                        filtered.map((option) => (
                            <div
                                key={option.value}
                                className="flex min-h-8 items-center gap-2 rounded-md px-2 py-2 text-xs hover:bg-muted/60 max-sm:min-h-11"
                            >
                                <Checkbox
                                    checked={selected.has(option.value)}
                                    onChange={() => toggle(option.value)}
                                    label={option.label}
                                />
                                <button
                                    type="button"
                                    onClick={() => toggle(option.value)}
                                    className="min-w-0 flex-1 truncate text-left"
                                >
                                    {option.label}
                                </button>
                            </div>
                        ))
                    )}
                </div>
                <div className="flex items-center justify-between gap-2 border-t border-border/70 px-2 py-2 text-[11px] text-muted-foreground">
                    <span className="truncate">{summary(value.length)}</span>
                    <button
                        type="button"
                        disabled={value.length === 0}
                        onClick={() => onChange([])}
                        className="shrink-0 text-primary hover:underline disabled:opacity-40 disabled:no-underline"
                    >
                        {t('channelsClear')}
                    </button>
                </div>
            </PopoverContent>
        </Popover>
    );
}