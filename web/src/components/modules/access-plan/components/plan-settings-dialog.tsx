'use client';

import { useState } from 'react';
import { PencilLine } from 'lucide-react';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { decideDialogClose } from '../edit-state';
import { accessPlanText } from '../text';
import { BillingRulesEditor } from './billing-rules-editor';
import { PlanBasicsEditor } from './plan-basics-editor';
import { UnsavedChangesConfirm } from './unsaved-changes-confirm';

export function PlanSettingsDialog({
    plan,
    plans,
    modelNames,
}: {
    plan: AccessPlan;
    plans?: AccessPlan[];
    modelNames: string[];
}) {
    const t = accessPlanText;
    const [open, setOpen] = useState(false);
    const [billingDirty, setBillingDirty] = useState(false);
    const [confirmCloseOpen, setConfirmCloseOpen] = useState(false);
    const close = () => {
        setConfirmCloseOpen(false);
        setBillingDirty(false);
        setOpen(false);
    };
    const onOpenChange = (next: boolean) => {
        if (next) {
            setOpen(true);
            return;
        }
        if (decideDialogClose(billingDirty) === 'confirm') {
            setConfirmCloseOpen(true);
            return;
        }
        close();
    };

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <UnsavedChangesConfirm open={confirmCloseOpen} onKeepEditing={() => setConfirmCloseOpen(false)} onDiscard={close} />
            <DialogTrigger asChild>
                <Button type="button" variant="outline" className="rounded-xl">
                    <PencilLine className="size-4" />
                    <span className="min-w-0 truncate">{t('routes.settingsButton')}</span>
                </Button>
            </DialogTrigger>
            <DialogContent className="w-[calc(100vw-1rem)] max-w-full overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-w-5xl">
                <DialogHeader className="border-b border-border px-4 py-4 pr-12 sm:px-5">
                    <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2">
                        {t('routes.manageTitle')}
                        <span className="min-w-0 truncate text-sm font-normal text-muted-foreground">
                            {plan.display_name || plan.slug}
                        </span>
                    </DialogTitle>
                    <DialogDescription>{t('routes.manageHint')}</DialogDescription>
                </DialogHeader>
                <div className="grid max-h-[calc(100dvh-10rem)] gap-3 overflow-y-auto px-4 py-4 sm:px-5 lg:grid-cols-2">
                    {/* 只按方案 id 换实例：带 updated_at 的 key 会在保存/回刷时整块重挂载，正在改的草稿当场丢掉。
                        服务器数据由编辑器内部在「没改动、没在保存」时原地跟上。 */}
                    <PlanBasicsEditor key={`basic-${plan.id}`} plan={plan} />
                    <BillingRulesEditor
                        key={`billing-${plan.id}`}
                        plan={plan}
                        plans={plans}
                        modelNames={modelNames}
                        onDirtyChange={setBillingDirty}
                    />
                </div>
            </DialogContent>
        </Dialog>
    );
}
