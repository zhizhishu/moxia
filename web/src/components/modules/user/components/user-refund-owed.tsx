'use client';

import { useInfiniteQuery } from '@tanstack/react-query';
import { useTranslations } from 'next-intl';
import { apiClient } from '@/api/client';
import { useAuthStore } from '@/api/endpoints/user';
import { btn } from './ui-bits';

type RefundPage = {
    rows: { task_id: string; refund_owed_amount: number }[];
    next_before?: string;
};

export function UserRefundOwed({ userId }: { userId: number }) {
    const t = useTranslations('user.drawer.ledger');
    const viewer = useAuthStore((state) => state.sessionId);
    const query = useInfiniteQuery({
        queryKey: ['users', 'balance-refund-owed', viewer, userId],
        initialPageParam: '',
        queryFn: ({ pageParam }) => apiClient.get<RefundPage>(
            `/api/v1/user/balance-log?id=${userId}&view=refund_owed&before=${encodeURIComponent(pageParam)}`
        ),
        getNextPageParam: (page) => page.next_before || undefined,
        enabled: Boolean(viewer && userId > 0),
    });
    if (query.isError) return <p role="status" className="mt-4 text-xs text-destructive">{t('owedUnavailable')}</p>;
    const rows = query.data?.pages.flatMap((page) => page.rows) ?? [];
    if (!rows.length) return null;
    return (
        <div className="mt-4 min-w-0 space-y-2">
            <h5 className="text-xs font-medium">{t('owedTitle')}</h5>
            <ul className="space-y-2 text-xs">
                {rows.map((row) => (
                    <li key={row.task_id} className="flex min-w-0 flex-wrap justify-between gap-2">
                        <bdi className="min-w-0 wrap-anywhere font-mono">{row.task_id}</bdi>
                        <bdi className="tabular-nums">{String(row.refund_owed_amount)} USD</bdi>
                    </li>
                ))}
            </ul>
            {query.hasNextPage && <button type="button" className={btn} disabled={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}>{t('more')}</button>}
        </div>
    );
}
