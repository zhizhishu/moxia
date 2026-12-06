'use client';

import { useEffect, useState } from 'react';

import { type RelayLogSeverity } from '@/api/endpoints/log';
// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { AlertCircle, CheckCircle2, Circle, X } from 'lucide-react';
export function useDebouncedValue<T>(value: T, delayMs: number): T {
    const [debounced, setDebounced] = useState(value);
    useEffect(() => {
        const timer = setTimeout(() => setDebounced(value), delayMs);
        return () => clearTimeout(timer);
    }, [value, delayMs]);
    return debounced;
}
export type LogSeverityFilter = RelayLogSeverity | 'all';
export type LogDateRangeShortcut = 'today' | 'last7Days' | 'last30Days' | 'all';

/**
 * 把计数压成紧凑写法，避免六位数（如 13,858）把筛选行撑爆而挤掉行尾控件。
 * 10000 以下保值不动（用户能看准精确数）；10000 起缩写、精确值走 title。
 */
export function formatBadgeCount(value: number): string {
    if (value < 10_000) return value.toLocaleString();
    if (value < 1_000_000) return `${(value / 1000).toFixed(value < 100_000 ? 1 : 0)}k`;
    return `${(value / 1_000_000).toFixed(1)}M`;
}

export const severityFilters: Array<{ id: LogSeverityFilter; icon: typeof Circle; className: string }> = [
    { id: 'all', icon: Circle, className: 'text-muted-foreground' },
    { id: 'success', icon: CheckCircle2, className: 'text-emerald-600 dark:text-emerald-400' },
    { id: 'warn', icon: AlertCircle, className: 'text-amber-600 dark:text-amber-300' },
    { id: 'error', icon: AlertCircle, className: 'text-destructive' },
];

// value = endpoint family prefix; backend matches by family (exact or
// "<value>_<variant>"), so e.g. 'gemini' catches gemini_generate_content /
// gemini_stream_generate_content, 'images' catches images_generations, etc.
export const endpointFilters = [
    { value: '', label: '全部端点' },
    { value: 'chat', label: 'chat' },
    { value: 'responses', label: 'responses' },
    { value: 'messages', label: 'messages' },
    { value: 'gemini', label: 'gemini' },
    { value: 'embeddings', label: 'embeddings' },
    { value: 'images', label: 'images' },
    { value: 'audio', label: 'audio' },
    { value: 'videos', label: 'videos' },
    { value: 'completions', label: 'completions' },
    { value: 'edits', label: 'edits' },
    { value: 'moderations', label: 'moderations' },
    { value: 'rerank', label: 'rerank' },
    // 决策类端点（systemone）。不加这一项的话日志页筛选器选不到，
    // 只能在搜索框里靠文本匹配摸到 —— 但 request_endpoint 已经落成
    // "systemone"，加一项就能像其它端点一样筛。
    { value: 'systemone', label: 'systemone' },
    { value: 'model_test_chat', label: 'model test chat' },
    { value: 'model_test_responses', label: 'model test responses' },
    { value: 'model_test_anthropic_messages', label: 'model test messages' },
    { value: 'model_test_gemini', label: 'model test gemini' },
    { value: 'model_test_embeddings', label: 'model test embeddings' },
] as const;

// Unified provider taxonomy options
export const providerFilters = [
    { value: '', label: '全部厂商' },
    { value: 'openai', label: 'OpenAI (GPT/o1/o3/o4)' },
    { value: 'anthropic', label: 'Anthropic (Claude)' },
    { value: 'google', label: 'Google (Gemini)' },
    { value: 'deepseek', label: 'DeepSeek' },
    { value: 'xai', label: 'xAI (Grok)' },
    { value: 'alibaba', label: 'Alibaba (Qwen/通义)' },
    { value: 'zhipuai', label: 'Zhipu (GLM/智谱)' },
    { value: 'minimax', label: 'MiniMax (海螺)' },
    { value: 'moonshotai', label: 'Moonshot (Kimi)' },
    { value: 'mistral', label: 'Mistral' },
    { value: 'meta', label: 'Meta (Llama)' },
    { value: 'bytedance', label: 'ByteDance (豆包)' },
    { value: 'baidu', label: 'Baidu (文心)' },
    { value: 'tencent', label: 'Tencent (混元)' },
] as const;

// 日期快捷标签的文案走 log.list.dateRanges.*（三个语言包同键），这里只留 id。
export const dateRangeShortcuts: Array<{ id: LogDateRangeShortcut }> = [
    { id: 'today' },
    { id: 'last7Days' },
    { id: 'last30Days' },
    { id: 'all' },
];
export const DATE_RANGE_MAX_DAYS = 90;

export function localDateInput(date: Date) {
    const pad = (n: number) => String(n).padStart(2, '0');
    return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

export function parseLocalDateInput(value: string) {
    if (!value) return undefined;
    const [year, month, day] = value.split('-').map(Number);
    if (!Number.isFinite(year) || !Number.isFinite(month) || !Number.isFinite(day)) return undefined;
    return new Date(year, month - 1, day);
}

export function addLocalDays(date: Date, days: number) {
    const nextDate = new Date(date);
    nextDate.setDate(nextDate.getDate() + days);
    return nextDate;
}

export function inclusiveDaySpan(from: Date, to: Date) {
    const start = new Date(from.getFullYear(), from.getMonth(), from.getDate());
    const end = new Date(to.getFullYear(), to.getMonth(), to.getDate());
    return Math.floor((end.getTime() - start.getTime()) / 86_400_000) + 1;
}

export function clampDateRangeToMaxDays(from: Date, to: Date, today: Date): { from: Date; to: Date } {
    const earliest = addLocalDays(today, -(DATE_RANGE_MAX_DAYS - 1));
    let start = from < earliest ? earliest : from;
    let end = to > today ? today : to;
    if (start > end) start = end;
    if (inclusiveDaySpan(start, end) > DATE_RANGE_MAX_DAYS) {
        start = addLocalDays(end, -(DATE_RANGE_MAX_DAYS - 1));
        if (start < earliest) start = earliest;
    }
    return { from: start, to: end };
}

export function resolveDateRangeShortcut(shortcut: LogDateRangeShortcut, todayLabel: string) {
    const todayDate = parseLocalDateInput(todayLabel) ?? new Date();

    if (shortcut === 'all') {
        return { startDate: '', endDate: '' };
    }

    if (shortcut === 'last7Days') {
        return { startDate: localDateInput(addLocalDays(todayDate, -6)), endDate: todayLabel };
    }

    if (shortcut === 'last30Days') {
        return { startDate: localDateInput(addLocalDays(todayDate, -29)), endDate: todayLabel };
    }
    return { startDate: todayLabel, endDate: todayLabel };
}

export function startOfLocalDayUnix(value: string) {
    const date = parseLocalDateInput(value);
    if (!date) return undefined;
    date.setHours(0, 0, 0, 0);
    return Math.floor(date.getTime() / 1000);
}

export function endOfLocalDayUnix(value: string) {
    const date = parseLocalDateInput(value);
    if (!date) return undefined;
    date.setHours(23, 59, 59, 999);
    return Math.floor(date.getTime() / 1000);
}

export function resolveLogTimeRange(startDate: string, endDate: string) {
    if (!startDate && !endDate) {
        return { startTime: undefined, endTime: undefined };
    }
    const resolvedStartDate = startDate || endDate;
    const resolvedEndDate = endDate || startDate;

    return {
        startTime: startOfLocalDayUnix(resolvedStartDate),
        endTime: endOfLocalDayUnix(resolvedEndDate),
    };
}

/** 生效筛选的可删除小药丸：点 × 清掉这一维筛选，让「现在到底在看什么」一目了然。 */
export function FilterPill({ label, clearLabel, onClear }: { label: string; clearLabel: string; onClear: () => void }) {
    return (
        <span className="inline-flex items-center gap-1 rounded-full border border-primary/30 bg-primary/10 py-0.5 pl-2.5 pr-1 text-xs font-medium text-primary">
            <span className="max-w-[14rem] truncate">{label}</span>
            <button
                type="button"
                onClick={onClear}
                aria-label={clearLabel}
                // 药丸本身是紧凑芯片：移动端全局 44px 点击区会把这个 16px 的 × 撑成方块，
                // 一排生效筛选因此变成好几行。data-compact="true" 是 globals.css 留的
                // 紧凑出口，min-h-0 min-w-0 再显式压掉最小尺寸。
                data-compact="true"
                className="grid size-4 min-h-0 min-w-0 place-items-center rounded-full text-primary/70 transition-colors hover:bg-primary/20 hover:text-primary"
            >
                <X className="size-3" />
            </button>
        </span>
    );
}


/**
 * 日志页面组件
 * - 初始加载 pageSize 条历史日志
 * - SSE 实时推送新日志
 * - 滚动自动加载更多
 */
