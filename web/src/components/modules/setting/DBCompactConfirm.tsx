'use client';

import { useState } from 'react';
import type { ReactElement } from 'react';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { SlideConfirm } from '../../ui/slide-confirm';

/**
 * 压缩数据库的确认框：原生的 window.confirm 换成库内弹窗。
 *
 * VACUUM 期间整个库被独占，提示文本必须原样可读（换行保留），确认动作走右滑防止误触；
 * 触发按钮由调用方作为 children 传入（disabled / 文案状态都留在那一行）。
 */
export function DBCompactConfirm({ title, message, confirmLabel, onConfirm, children }: {
    title: string;
    message: string;
    confirmLabel: string;
    onConfirm: () => void;
    children: ReactElement;
}) {
    const [open, setOpen] = useState(false);
    return (
        <Dialog open={open} onOpenChange={setOpen}>
            <DialogTrigger asChild>{children}</DialogTrigger>
            <DialogContent>
                <DialogHeader>
                    <DialogTitle>{title}</DialogTitle>
                    <DialogDescription className="whitespace-pre-line">{message}</DialogDescription>
                </DialogHeader>
                <DialogFooter>
                    <SlideConfirm
                        label={confirmLabel}
                        onConfirm={() => {
                            onConfirm();
                            setOpen(false);
                        }}
                        className="w-full sm:w-64"
                    />
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
