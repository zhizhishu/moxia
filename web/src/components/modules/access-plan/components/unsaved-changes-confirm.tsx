'use client';

import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';

/**
 * 关编辑弹窗时有没保存的改动：问一句再关。文案走 next-intl（accessPlan.unsaved）。
 * 叠在原弹窗上面的小弹窗：点外面 / Esc = 继续编辑，只有点「不保存」才真关。
 */
export function UnsavedChangesConfirm({ open, onKeepEditing, onDiscard }: { open: boolean; onKeepEditing: () => void; onDiscard: () => void }) {
    const t = useTranslations('accessPlan.unsaved');
    return (
        <Dialog open={open} onOpenChange={(next) => { if (!next) onKeepEditing(); }}>
            <DialogContent
                showCloseButton={false}
                data-testid="unsaved-confirm"
                className="w-[calc(100vw-2rem)] max-w-sm gap-3 rounded-2xl border-border bg-card p-5 sm:max-w-sm"
            >
                <DialogHeader className="text-left">
                    <DialogTitle className="text-base">{t('title')}</DialogTitle>
                    <DialogDescription>{t('description')}</DialogDescription>
                </DialogHeader>
                <DialogFooter className="flex-row justify-end gap-2">
                    <Button type="button" variant="outline" className="rounded-xl" onClick={onKeepEditing} autoFocus>
                        {t('keepEditing')}
                    </Button>
                    <Button type="button" variant="destructive" className="rounded-xl" onClick={onDiscard}>
                        {t('discard')}
                    </Button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
