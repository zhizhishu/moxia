'use client';

import { ChevronLeft, ChevronRight } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import { pageButtons } from '../lib/user-filters';
import { iconBtn } from './ui-bits';

// 表格底部分页：共 N 条 · 每页 M 条 + 页码（用户页、API Key 页共用）。
// 334px 手机：整行允许换行，数字页码收成「当前 / 总数」，翻页键是 44x44 真实命中区；
// >=640px 一行放得下，页码按钮、间距、桌面尺寸都和原来一致。
export function Pager({ page, pages, total, size, onPage, summary }: { page: number; pages: number; total: number; size: number; onPage: (p: number) => void; summary?: string }) {
    const t = useTranslations('user.pager');
    return (
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-4 py-3 text-xs text-muted-foreground">
            <span className="min-w-0">{summary ?? t('summary', { total, size })}</span>
            <div className="flex min-w-0 flex-wrap items-center justify-end gap-1">
                <button type="button" aria-label={t('prev')} className={cn(iconBtn, 'max-sm:size-11')} disabled={page <= 1} onClick={() => onPage(page - 1)}><ChevronLeft className="size-4" /></button>
                <span className="px-1 tabular-nums whitespace-nowrap sm:hidden">{page} / {pages}</span>
                <span className="hidden items-center gap-1 sm:flex">
                    {pageButtons(page, pages).map((n, i) => n === 0
                        ? <span key={`gap-${i}`} className="px-1">…</span>
                        : (
                            <button key={n} type="button" onClick={() => onPage(n)} className={cn('inline-flex size-8 items-center justify-center rounded-lg', n === page ? 'bg-muted font-medium text-foreground' : 'hover:bg-muted/60')}>{n}</button>
                        ))}
                </span>
                <button type="button" aria-label={t('next')} className={cn(iconBtn, 'max-sm:size-11')} disabled={page >= pages} onClick={() => onPage(page + 1)}><ChevronRight className="size-4" /></button>
            </div>
        </div>
    );
}
