'use client';

import { AlertCircle, Loader2, RotateCcw } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { getApiErrorMessage } from '@/api/error-message';
import { cn } from '@/lib/utils';
import { btn } from './ui-bits';

/**
 * 查询失败的统一展示：真实原因 + 可点的重试按钮。
 *
 * 失败绝不停在转圈：原因走共享的 getApiErrorMessage（已知后端错误本地化，
 * 未知错误保留原文），只有 error 里确实没有可读文案时才用 fallback。
 */
export function LoadFailure({ error, fallback, onRetry, retrying }: {
    error: unknown;
    fallback: string;
    onRetry: () => void;
    retrying?: boolean;
}) {
    // locale 由 Track8 统一维护，本轨道不新增 key；复用现有通用的「重试」文案。
    const t = useTranslations('usageReport');
    return (
        <div role="alert" data-load-failure className="flex flex-col gap-3 rounded-2xl border border-destructive/40 bg-destructive/5 px-4 py-3 text-sm text-destructive sm:flex-row sm:items-center">
            <AlertCircle className="size-4 shrink-0" />
            <p className="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">{getApiErrorMessage(error, fallback)}</p>
            <button type="button" className={cn(btn, 'shrink-0')} disabled={retrying} onClick={onRetry}>
                {retrying ? <Loader2 className="size-4 animate-spin" /> : <RotateCcw className="size-4" />}
                {t('retry')}
            </button>
        </div>
    );
}

/** 首次加载：明确的 pending 状态，不把「还没数据」当成出错了。 */
export function LoadPending({ label }: { label?: string }) {
    return (
        <div role="status" className="flex items-center justify-center gap-2 py-16 text-sm text-muted-foreground">
            <Loader2 className="size-5 animate-spin" />
            {label && <span>{label}</span>}
        </div>
    );
}
