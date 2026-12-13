import type { RelayLog } from '@/api/endpoints/log';
import { useLocale, useFormatter, useNow } from 'next-intl';

export const card = 'min-w-0 space-y-4 rounded-3xl border border-border bg-card p-4 md:space-y-6 md:p-6';

export function money(cost: number) {
    if (cost === 0) return '$0';
    if (cost > 0 && cost < 0.0001) return '<$0.0001';
    return `$${cost.toFixed(cost >= 100 ? 2 : 4)}`;
}

export function toolName(log: RelayLog) {
    switch (log.request_endpoint) {
        case 'images_generations': return 'generate_image';
        case 'images_edits': return 'edit_image';
        case 'mcp_list_image_models': return 'list_image_models';
        default: return log.request_path?.split('/').pop() || log.request_endpoint || 'MCP';
    }
}

export function clientName(value: string) {
    return value.replace(/^moxia-mcp\/1\.0\s*/i, '').trim();
}

// 整页共用一个时钟，避免每行各自开定时器。
export function useActivityTime() {
    const now = useNow({ updateInterval: 30_000 });
    const fmt = useFormatter();
    const locale = useLocale().replace('_', '-');
    return (seconds: number) => {
        if (!seconds) return null;
        const date = new Date(seconds * 1000);
        return <time dateTime={date.toISOString()} title={date.toLocaleString(locale)}
            className="shrink-0 text-xs font-normal text-muted-foreground tabular-nums">
            {fmt.relativeTime(date, now)}
        </time>;
    };
}

export type ActivityTime = ReturnType<typeof useActivityTime>;
