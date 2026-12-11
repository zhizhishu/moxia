'use client';

import { useState, type ReactNode } from 'react';
import { useIsMobile } from '@/hooks/useIsMobile';
import { btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { BottomSheet } from '../../ui/bottom-sheet';

// 记录卡片的「查看原文」入口：手机（<md）用手势底部抽屉拉起完整原文（原字原样，不截断）；
// 其它情况（含 SSR 首帧，useIsMobile 服务端快照为 false）退回原来的行内展开，渲染结果与旧版一致。
export function RecordDetailSheet({ expanded, onToggle, expandLabel, collapseLabel, title, description, children }: {
    expanded: boolean;
    onToggle: () => void;
    expandLabel: string;
    collapseLabel: string;
    title?: ReactNode;
    description?: ReactNode;
    children: ReactNode;
}) {
    const isMobile = useIsMobile();
    const [open, setOpen] = useState(false);
    const cls = cn(btn, 'h-7 px-2 text-xs max-sm:min-h-11');
    if (!isMobile) {
        return (
            <button type="button" data-compact="true" className={cls} aria-expanded={expanded} aria-label={expanded ? collapseLabel : expandLabel} onClick={onToggle}>
                {expanded ? collapseLabel : expandLabel}
            </button>
        );
    }
    return (
        <>
            <button type="button" data-compact="true" className={cls} aria-haspopup="dialog" aria-label={expandLabel} onClick={() => setOpen(true)}>
                {expandLabel}
            </button>
            <BottomSheet open={open} onOpenChange={setOpen} title={title} description={description}>
                <div className="flex min-w-0 max-w-full flex-col gap-2">{children}</div>
            </BottomSheet>
        </>
    );
}
