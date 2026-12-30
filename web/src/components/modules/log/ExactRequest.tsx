'use client';

import { useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ArrowUpRight, Loader2, X } from 'lucide-react';
import { fetchLogById } from '@/api/endpoints/log';
import { useAuthStore } from '@/api/endpoints/user';
import { LogCard } from './Item';
import { validLogID } from './request-number';

type Props = { id: string; onDismiss: () => void; freeze: () => void };

// This sits outside the paginated list. Looking up one retained row must not
// reset the current range, export filters, live buffer or scroll position.
export function ExactRequest({ id, onDismiss, freeze }: Props) {
    const actor = useAuthStore(state => state.user);
    const owner = actor?.role === 'admin' ? actor.id : undefined;
    const [open, setOpen] = useState(false);
    const button = useRef<HTMLButtonElement>(null);
    const valid = !!owner && validLogID(id);
    const query = useQuery({
        queryKey: ['relay-log-direct', owner, id],
        enabled: open && valid,
        queryFn: ({ signal }) => fetchLogById(id, signal),
        retry: false, gcTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false,
    });
    if (!valid) return null;
    const missing = (query.error as { code?: number } | null)?.code === 404;
    const dismiss = () => {
        setOpen(false);
        onDismiss();
    };
    return <div className="flex min-w-0 flex-wrap items-center gap-x-2 text-sm" data-log-direct>
        <button type="button" ref={button} className="inline-flex min-h-11 min-w-0 flex-1 items-center gap-1 text-left font-medium text-primary"
            onClick={() => {
                if (open && query.isError) { void query.refetch(); return; }
                freeze(); setOpen(true);
            }} disabled={query.isFetching}>
            {query.isFetching ? <Loader2 className="size-4 shrink-0 motion-safe:animate-spin" /> : <ArrowUpRight className="size-4 shrink-0" />}
            <span className="min-w-0 break-all">{open && query.isError ? '重查' : '按请求号查看'} #{id}</span>
        </button>
        <button type="button" onClick={dismiss} aria-label="取消按编号查看" className="grid size-11 shrink-0 place-items-center rounded-lg hover:bg-muted"><X className="size-4" /></button>
        {open && query.isError && <span role="alert" className="w-full text-xs text-destructive">{missing ? '没找到这条记录，请核对编号或日志保留期。' : '暂时无法读取这条日志，请重试。'}</span>}
        {open && query.isSuccess && !query.isFetching && <LogCard detailOnly detailOpen log={query.data} directID={id}
            onDetailOpenChange={(_, next) => {
                if (next) return;
                setOpen(false);
                button.current?.focus({ preventScroll: true });
            }} />}
    </div>;
}
