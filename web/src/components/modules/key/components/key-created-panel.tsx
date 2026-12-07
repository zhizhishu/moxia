'use client';

import { Check, Copy } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useCopyToClipboard } from '@uidotdev/usehooks';
import type { APIKey } from '@/api/endpoints/apikey';
import { DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import { btn, btnPrimary, label } from '@/components/modules/user/components/ui-bits';
import { useBaseUrl } from './key-guide-dialog';

/**
 * 新建成功的一次性回显（照 guest-dialog 的 Created 配方）：Base URL + 完整 Key，各自能复制，
 * 也能一次复制两者，点「完成」关窗。
 *
 * 完整 Key 只在这一次出现：父组件只在内存里留这一份（不写缓存 / 不落存储），关窗即清，
 * 之后要看只能去列表点复制。编辑已有 Key 的流程不走这里。
 */
export function KeyCreatedPanel({ created, onDone }: { created: APIKey; onDone: () => void }) {
    const t = useTranslations('keys.drawer');
    const baseUrl = useBaseUrl();
    const [, copy] = useCopyToClipboard();
    const both = `${t('createdBaseUrl')}: ${baseUrl}\n${t('createdKey')}: ${created.api_key}`;
    const row = (name: string, value: string) => (
        <div>
            <div className={label}>{name}</div>
            <div className="flex items-center gap-2 rounded-xl border border-border bg-muted/30 px-3 py-2">
                <code className="min-w-0 flex-1 font-mono text-[13px] break-all">{value}</code>
                <button type="button" data-compact="true" className={cn(btn, 'h-8 shrink-0 px-2 max-sm:min-h-11')} onClick={async () => { await copy(value); toast.success(t('copied')); }}><Copy className="size-3.5" />{t('copy')}</button>
            </div>
        </div>
    );
    return (
        <>
            <DialogHeader className="shrink-0 border-b border-border px-4 pt-5 pb-4 sm:px-6">
                <DialogTitle className="flex items-center gap-2">
                    <span className="inline-flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/15 text-primary"><Check className="size-4" /></span>
                    {t('createdTitle', { name: created.name })}
                </DialogTitle>
                <DialogDescription className="text-xs">{t('createdHint')}</DialogDescription>
            </DialogHeader>
            <div className="min-h-0 flex-auto space-y-4 overflow-y-auto overscroll-contain px-4 py-5 sm:px-6">
                {row(t('createdBaseUrl'), baseUrl)}
                {row(t('createdKey'), created.api_key)}
            </div>
            <div className="flex flex-wrap items-center gap-2 border-t border-border bg-card px-4 py-4 sm:px-6">
                <button type="button" className={cn(btn, 'max-sm:min-h-11')} onClick={async () => { await copy(both); toast.success(t('copied')); }}><Copy className="size-4" />{t('createdCopyBoth')}</button>
                <button type="button" className={cn(btnPrimary, 'ml-auto max-sm:min-h-11')} onClick={onDone}><Check className="size-4" />{t('createdDone')}</button>
            </div>
        </>
    );
}
