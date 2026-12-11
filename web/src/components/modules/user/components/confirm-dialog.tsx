'use client';

import type { ReactNode } from 'react';
import { Loader2 } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { SlideConfirm } from '../../../ui/slide-confirm';
import { btn, btnDanger, btnPrimary } from './ui-bits';

export function ConfirmDialog({ open, onOpenChange, title, description, confirmLabel, danger, pending, confirmDisabled, slide, onConfirm, children }: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    title: string;
    description?: ReactNode;
    confirmLabel: string;
    danger?: boolean;
    pending?: boolean;
    confirmDisabled?: boolean;
    /** 高风险操作改成右滑确认；默认 false，旧调用渲染完全不变。 */
    slide?: boolean;
    onConfirm: () => void;
    children?: ReactNode;
}) {
    const t = useTranslations('user.common');
    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <DialogContent className="sm:max-w-[440px]">
                <DialogHeader>
                    <DialogTitle>{title}</DialogTitle>
                    {description && <DialogDescription>{description}</DialogDescription>}
                </DialogHeader>
                {children}
                <DialogFooter>
                    <button type="button" className={btn} onClick={() => onOpenChange(false)}>{t('cancel')}</button>
                    {slide ? (
                        <SlideConfirm
                            key={pending ? 'pending' : 'idle'}
                            label={confirmLabel}
                            onConfirm={onConfirm}
                            disabled={pending || confirmDisabled}
                            className="w-full sm:w-64"
                        />
                    ) : (
                        <button type="button" className={danger ? btnDanger : btnPrimary} disabled={pending || confirmDisabled} onClick={onConfirm}>
                            {pending && <Loader2 className="size-4 animate-spin" />}
                            {confirmLabel}
                        </button>
                    )}
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
