'use client';

import { useState } from 'react';
import { CircleHelp, Loader2, PencilLine, Save, ShieldCheck, Trash2 } from 'lucide-react';
import { type AccessPlan, useDeleteAccessPlan, useUpdateAccessPlan } from '@/api/endpoints/access-plan';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { toast } from '@/components/common/Toast';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { decideDialogClose, sameDraft } from '../edit-state';
import { apiErrorMessage, normalizeSlug, planTitle } from '../helpers';
import { accessPlanText } from '../text';
import { UnsavedChangesConfirm } from './unsaved-changes-confirm';

// 最大并发数上限（与后端 Validate、用户弹窗同档）：0 = 跟随全站默认，越界值保存前夹回上限。
const MAX_CONCURRENT_LIMIT = 100000;

// 细节收进 ? 气泡（沿用渠道表单 HelpTip 的写法）：正文只留「0 / 留空」一句，优先级和 429 说明点开才看。
function RequestLimitHelp({ text, label }: { text: string; label: string }) {
    return (
        <Tooltip side="top" sideOffset={8}>
            <TooltipTrigger asChild>
                <button
                    type="button"
                    data-compact="true"
                    aria-label={label}
                    className="inline-flex size-6 min-h-0 min-w-0 shrink-0 items-center justify-center rounded-full align-middle text-muted-foreground hover:text-foreground"
                >
                    <CircleHelp className="size-3.5" />
                </button>
            </TooltipTrigger>
            <TooltipContent className="max-w-72">{text}</TooltipContent>
        </Tooltip>
    );
}

export function PlanBasicsEditor({ plan }: { plan: AccessPlan }) {
    const t = accessPlanText;
    const updatePlan = useUpdateAccessPlan();
    const deletePlan = useDeleteAccessPlan();
    const [open, setOpen] = useState(false);
    const [displayName, setDisplayName] = useState(plan.display_name);
    const [slug, setSlug] = useState(plan.slug);
    const [enabled, setEnabled] = useState(plan.enabled);
    const [isDefault, setIsDefault] = useState(plan.is_default);
    // 请求限制的四列（数字字符串；空 = 0 = 跟随全站默认）。
    const [requestLimitRequests, setRequestLimitRequests] = useState(String(plan.request_limit_requests ?? 0));
    const [requestLimitSuccess, setRequestLimitSuccess] = useState(String(plan.request_limit_success ?? 0));
    const [requestLimitTpm, setRequestLimitTpm] = useState(String(plan.request_limit_tpm ?? 0));
    const [requestLimitMaxConcurrent, setRequestLimitMaxConcurrent] = useState(String(plan.request_limit_max_concurrent ?? 0));
    const [confirmDelete, setConfirmDelete] = useState(false);
    const [confirmCloseOpen, setConfirmCloseOpen] = useState(false);
    // 打开弹窗那一刻的值：草稿从它起步，也拿它判断改没改（列表回刷不会改到正在编辑的草稿）。
    const draftOf = (p: AccessPlan) => ({
        displayName: p.display_name,
        slug: p.slug,
        enabled: p.enabled,
        isDefault: p.is_default,
        requestLimitRequests: String(p.request_limit_requests ?? 0),
        requestLimitSuccess: String(p.request_limit_success ?? 0),
        requestLimitTpm: String(p.request_limit_tpm ?? 0),
        requestLimitMaxConcurrent: String(p.request_limit_max_concurrent ?? 0),
    });
    const [openedWith, setOpenedWith] = useState(() => draftOf(plan));
    const currentDraft = { displayName, slug, enabled, isDefault, requestLimitRequests, requestLimitSuccess, requestLimitTpm, requestLimitMaxConcurrent };
    const dirty = open && !sameDraft(currentDraft, openedWith);
    const openEditor = () => {
        const base = draftOf(plan);
        setOpenedWith(base);
        setDisplayName(base.displayName);
        setSlug(base.slug);
        setEnabled(base.enabled);
        setIsDefault(base.isDefault);
        setRequestLimitRequests(base.requestLimitRequests);
        setRequestLimitSuccess(base.requestLimitSuccess);
        setRequestLimitTpm(base.requestLimitTpm);
        setRequestLimitMaxConcurrent(base.requestLimitMaxConcurrent);
        setConfirmDelete(false);
        setOpen(true);
    };
    const onOpenChange = (next: boolean) => {
        if (next) {
            openEditor();
            return;
        }
        if (decideDialogClose(dirty) === 'confirm') {
            setConfirmCloseOpen(true);
            return;
        }
        setOpen(false);
    };
    const closeEditor = () => {
        setConfirmCloseOpen(false);
        setOpen(false);
    };

    // 四项都只认非负整数；空串按 0（= 跟随全站默认）。负号在输入时就被剥掉，后端还会再拒一次。
    const limitNumber = (value: string) => {
        const n = Number.parseInt(value.trim() === '' ? '0' : value.trim(), 10);
        return Number.isFinite(n) && n > 0 ? n : 0;
    };

    const save = () => {
        updatePlan.mutate(
            {
                id: plan.id,
                display_name: displayName.trim(),
                slug: normalizeSlug(slug),
                enabled,
                is_default: isDefault,
                // 只写这四列（后端按指针处理，nil = 不改）；这里总是带上当前显示值。
                request_limit_requests: limitNumber(requestLimitRequests),
                request_limit_success: limitNumber(requestLimitSuccess),
                request_limit_tpm: limitNumber(requestLimitTpm),
                request_limit_max_concurrent: Math.min(limitNumber(requestLimitMaxConcurrent), MAX_CONCURRENT_LIMIT),
            },
            {
                onSuccess: () => {
                    closeEditor();
                    toast.success(t('toast.updated'));
                },
                onError: (error) => {
                    toast.error(t('toast.updateFailed'), { description: apiErrorMessage(error) });
                },
            }
        );
    };

    const remove = () => {
        if (!confirmDelete) {
            setConfirmDelete(true);
            return;
        }

        deletePlan.mutate(plan.id, {
            onSuccess: () => {
                closeEditor();
                toast.success(t('toast.deleted'));
            },
            onError: (error) => {
                toast.error(t('toast.deleteFailed'), { description: apiErrorMessage(error) });
            },
        });
    };

    const canSave = displayName.trim().length > 0 && normalizeSlug(slug).length > 0;

    return (
        <Dialog open={open} onOpenChange={onOpenChange}>
            <UnsavedChangesConfirm open={confirmCloseOpen} onKeepEditing={() => setConfirmCloseOpen(false)} onDiscard={closeEditor} />
            <div className="rounded-3xl border border-border bg-card p-5">
                <div className="flex flex-wrap items-center justify-between gap-3">
                    <div className="min-w-0">
                        <h3 className="flex items-center gap-2 text-base font-semibold">
                            <ShieldCheck className="size-5" />
                            {t('basic.title')}
                        </h3>
                        <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2 text-xs text-muted-foreground">
                            <span className="max-w-[14rem] truncate font-mono">{plan.slug}</span>
                            <Badge variant={plan.enabled ? 'secondary' : 'outline'}>
                                {plan.enabled ? t('status.enabled') : t('status.disabled')}
                            </Badge>
                            {plan.is_default && <Badge>{t('status.default')}</Badge>}
                        </div>
                    </div>
                    <DialogTrigger asChild>
                        <Button type="button" variant="outline" className="rounded-xl">
                            <PencilLine className="size-4" />
                            <span className="min-w-0 truncate">{t('routes.quickEdit')}</span>
                        </Button>
                    </DialogTrigger>
                </div>
            </div>

            <DialogContent className="w-[calc(100vw-1rem)] max-w-full overflow-hidden rounded-3xl border-border bg-card p-0 sm:max-w-2xl">
                <DialogHeader className="border-b border-border px-5 py-4 pr-12">
                    <DialogTitle className="flex min-w-0 items-center gap-2">
                        <ShieldCheck className="size-5" />
                        <span className="min-w-0 truncate">{planTitle(plan)}</span>
                    </DialogTitle>
                    <DialogDescription>{t('basic.title')}</DialogDescription>
                </DialogHeader>

                <div className="grid gap-3 px-5 py-4 md:grid-cols-2">
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.displayName')}
                        <Input
                            value={displayName}
                            onChange={(event) => setDisplayName(event.target.value)}
                            className="rounded-xl"
                        />
                    </label>
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.slug')}
                        <Input
                            value={slug}
                            onChange={(event) => setSlug(event.target.value)}
                            className="rounded-xl font-mono"
                        />
                        <span>{t('routes.slugHint')}</span>
                    </label>
                    <label className="flex items-center justify-between gap-3 rounded-2xl border border-border/70 bg-muted/20 px-3 py-2 text-sm">
                        <span>{t('basic.enabled')}</span>
                        <Switch checked={enabled} onCheckedChange={setEnabled} />
                    </label>
                    <label className="flex items-center justify-between gap-3 rounded-2xl border border-border/70 bg-muted/20 px-3 py-2 text-sm">
                        <span>{t('basic.defaultPlan')}</span>
                        <Switch checked={isDefault} onCheckedChange={setIsDefault} />
                    </label>
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.requestLimitRequests')}
                        <Input
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            placeholder="0"
                            value={requestLimitRequests}
                            onChange={(event) => setRequestLimitRequests(event.target.value.replace(/[^\d]/g, ''))}
                            className="rounded-xl"
                        />
                    </label>
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.requestLimitSuccess')}
                        <Input
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            placeholder="0"
                            value={requestLimitSuccess}
                            onChange={(event) => setRequestLimitSuccess(event.target.value.replace(/[^\d]/g, ''))}
                            className="rounded-xl"
                        />
                    </label>
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.requestLimitTpm')}
                        <Input
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            placeholder="0"
                            value={requestLimitTpm}
                            onChange={(event) => setRequestLimitTpm(event.target.value.replace(/[^\d]/g, ''))}
                            className="rounded-xl"
                        />
                    </label>
                    <label className="grid gap-1 text-xs text-muted-foreground">
                        {t('basic.requestLimitMaxConcurrent')}
                        <Input
                            type="number"
                            inputMode="numeric"
                            min={0}
                            max={MAX_CONCURRENT_LIMIT}
                            step={1}
                            placeholder="0"
                            value={requestLimitMaxConcurrent}
                            onChange={(event) => setRequestLimitMaxConcurrent(event.target.value.replace(/[^\d]/g, ''))}
                            className="rounded-xl"
                        />
                    </label>
                    <p className="flex flex-wrap items-center gap-1 text-xs leading-5 text-muted-foreground md:col-span-2">
                        {t('basic.requestLimitHint')}
                        <RequestLimitHelp text={t('basic.requestLimitHelp')} label={t('basic.requestLimit')} />
                    </p>
                    <p className="text-xs leading-5 text-muted-foreground md:col-span-2">{t('basic.requestLimitPlanHint')}</p>
                </div>

                <DialogFooter className="flex-col gap-2 border-t border-border px-5 py-3 sm:flex-row">
                    <DialogClose asChild>
                        <Button type="button" variant="outline" className="rounded-xl">
                            <span className="min-w-0 truncate">{t('actions.cancel')}</span>
                        </Button>
                    </DialogClose>
                    <Button
                        type="button"
                        variant={confirmDelete ? 'destructive' : 'outline'}
                        className="rounded-xl"
                        disabled={deletePlan.isPending}
                        onClick={remove}
                    >
                        {deletePlan.isPending ? <Loader2 className="size-4 animate-spin" /> : <Trash2 className="size-4" />}
                        <span className="min-w-0 truncate">{confirmDelete ? t('actions.confirmDelete') : t('actions.delete')}</span>
                    </Button>
                    <Button
                        type="button"
                        className="rounded-xl"
                        disabled={!canSave || updatePlan.isPending}
                        onClick={save}
                    >
                        {updatePlan.isPending ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        <span className="min-w-0 truncate">{t('actions.save')}</span>
                    </Button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
