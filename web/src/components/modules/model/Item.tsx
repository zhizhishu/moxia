'use client';

import { memo, useCallback, useId, useMemo, useState } from 'react';
import { Pencil, Trash2, ArrowDownToLine, ArrowUpFromLine, Lock, Timer } from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useTranslations } from 'next-intl';
import { useUpdateModel, useDeleteModel, useRestoreModelPrice, type LLMInfo } from '@/api/endpoints/model';
import { getModelIcon } from '@/lib/model-icons';
import { toast } from '@/components/common/Toast';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { SafeText } from '@/components/common/SafeText';
import { Dialog, DialogTrigger } from '@/components/ui/dialog';
import { ModelDeleteOverlay, ModelEditOverlay } from './ItemOverlays';
import { cn } from '@/lib/utils';
import { buildModelUpdatePayload, toPriceEditValues } from './price-edit';
import { displaySource, isZeroPrice, libraryPlaceholder } from './price-sync';
import { Hint } from './price-sync-ui';

interface ModelItemProps {
    model: LLMInfo;
    layout?: 'grid' | 'list';
}

export const ModelItem = memo(function ModelItem({ model, layout = 'grid' }: ModelItemProps) {
    const t = useTranslations('model');
    const isListLayout = layout === 'list';
    const [isEditOpen, setIsEditOpen] = useState(false);
    const [confirmDelete, setConfirmDelete] = useState(false);
    const instanceId = useId();
    const deleteLayoutId = `delete-btn-${model.name}-${instanceId}`;
    const [editValues, setEditValues] = useState(() => toPriceEditValues(model));

    const updateModel = useUpdateModel();
    const deleteModel = useDeleteModel();
    const restorePrice = useRestoreModelPrice();
    const source = displaySource(model);
    const placeholder = libraryPlaceholder(model);
    const shown = placeholder ?? model;
    const perCall = model.per_call ?? 0;
    const perCallOnly = perCall > 0 && isZeroPrice(model);

    const { Avatar: ModelAvatar, color: brandColor } = useMemo(() => getModelIcon(model.name), [model.name]);

    // Pending 请求在途时阻止编辑弹窗关闭（ESC/点外/取消按钮均 disabled）：不丢草稿、
    // 不中断在途 mutation 的成功/失败回调。
    const isEditPending = updateModel.isPending || restorePrice.isPending;

    const handleEditOpenChange = (open: boolean) => {
        if (!open && isEditPending) return;
        setIsEditOpen(open);
    };

    const closeEdit = useCallback(() => {
        setIsEditOpen(false);
    }, []);

    const handleEditClick = () => {
        setConfirmDelete(false);
        setEditValues(toPriceEditValues(model));
        // 开关由 DialogTrigger asChild 驱动，Radix 会把焦点还给触发按钮。
    };

    const handleCancelEdit = () => {
        closeEdit();
    };

    const handleSaveEdit = () => {
        updateModel.mutate(buildModelUpdatePayload(model.name, editValues), {
            onSuccess: () => {
                closeEdit();
                toast.success(t('toast.updated'));
            },
            onError: (error) => {
                toast.error(t('toast.updateFailed'), { description: error.message });
            }
        });
    };

    const handleRestore = () => {
        restorePrice.mutate(model.name, {
            onSuccess: () => {
                closeEdit();
                toast.success(t('overlay.toastRestored'));
            },
            onError: (error) => {
                toast.error(t('overlay.toastRestoreFailed'), { description: error.message });
            },
        });
    };

    const handleDeleteClick = () => {
        closeEdit();
        setConfirmDelete(true);
    };
    const handleCancelDelete = () => setConfirmDelete(false);
    const handleConfirmDelete = () => {
        deleteModel.mutate(model.name, {
            onSuccess: () => {
                setConfirmDelete(false);
                toast.success(t('toast.deleted'));
            },
            onError: (error) => {
                setConfirmDelete(false);
                toast.error(t('toast.deleteFailed'), { description: error.message });
            }
        });
    };

    return (
        <article
            className={cn(
                'group relative rounded-3xl border border-border bg-card transition-all duration-300 flex items-center',
                // 列表模式手机端收紧内边距/间距，把省下的宽度让给模型名和两行价格；
                // sm+ 回到原来的 p-4 gap-3，网格模式两种情况都保持原样。
                isListLayout ? 'p-3 gap-2.5 sm:p-4 sm:gap-3' : 'gap-3 p-4',
                (isEditOpen || confirmDelete) && 'z-50'
            )}
        >
        {/* Dialog Root 无 DOM 包裹：把整张卡片内容收进同一个 Radix context，
            编辑按钮用 DialogTrigger asChild，关闭后焦点自动回到触发按钮。 */}
        <Dialog open={isEditOpen} onOpenChange={handleEditOpenChange}>
            {isListLayout ? (
                // 手机端 40px、sm+ 52px：外层定尺寸 + 图标 100% 铺满（同日志卡片做法），
                // 只缩放不裁切，桌面列表与网格仍是 52px 原样。
                <div className="size-10 shrink-0 sm:size-[52px] [&_svg]:size-full">
                    <ModelAvatar size={52} style={{ width: '100%', height: '100%' }} />
                </div>
            ) : (
                <ModelAvatar size={52} />
            )}

            <div className="flex-1 min-w-0 flex flex-col justify-center gap-2">
                <div className="flex min-w-0 items-center gap-1.5">
                    {source === 'manual' && (
                        <Hint content={t('card.sourceManualTip')}>
                            <span
                                aria-label={t('card.sourceManual')}
                                className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-amber-500/12 text-amber-700 ring-1 ring-amber-500/25 dark:text-amber-400"
                            >
                                <Lock className="size-3" />
                            </span>
                        </Hint>
                    )}
                    <Tooltip side="top" sideOffset={10} align="start">
                        <TooltipTrigger className='min-w-0 text-base font-semibold text-card-foreground leading-tight'>
                            <SafeText value={model.name} className="block" />
                        </TooltipTrigger>
                        <TooltipContent key={model.name}>
                            <SafeText value={model.name} mode="wrap" className="max-w-72" />
                        </TooltipContent>
                    </Tooltip>
                </div>

                {source === 'none' ? (
                    <div className="min-w-0">
                        <span className="inline-flex max-w-full items-center rounded-full bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground ring-1 ring-border">{t('card.noPrice')}</span>
                        {!isListLayout && <p className="truncate text-xs text-muted-foreground mt-1">{t('card.noPriceSub')}</p>}
                    </div>
                ) : perCallOnly ? (
                    <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
                        <Timer className="size-3.5" style={{ color: brandColor }} />
                        {t('card.perCall')}
                        <span className="tabular-nums">${perCall.toFixed(2)}{t('card.perCallUnit')}</span>
                    </p>
                ) : isListLayout ? (
                    // 手机端两行（入 / 出 各一行、短标签），sm+ 回到单行 flex 排列；
                    // 不裁剪也不起横滚：条目自己换行，两个价格数字都不会再被裁掉。
                    <p className="flex flex-col gap-0.5 text-xs text-muted-foreground sm:flex-row sm:flex-wrap sm:items-center sm:gap-2 sm:text-sm">
                        <span className="inline-flex flex-wrap items-center gap-1">
                            <ArrowDownToLine className="size-3.5 shrink-0" style={{ color: brandColor }} />
                            <span className="sm:hidden">{t('card.inputCacheShort')}</span>
                            <span className="hidden sm:inline">{t('card.inputCache')}</span>
                            <span className="tabular-nums">{shown.input.toFixed(2)}/{shown.cache_read.toFixed(2)}$</span>
                        </span>
                        <span className="hidden text-muted-foreground/60 sm:inline">|</span>
                        <span className="inline-flex flex-wrap items-center gap-1">
                            <ArrowUpFromLine className="size-3.5 shrink-0" style={{ color: brandColor }} />
                            <span className="sm:hidden">{t('card.outputCacheShort')}</span>
                            <span className="hidden sm:inline">{t('card.outputCache')}</span>
                            <span className="tabular-nums">{shown.output.toFixed(2)}/{shown.cache_write.toFixed(2)}$</span>
                        </span>
                        {placeholder && (
                            <Hint content={t('card.placeholderTip')}>
                                <span className="text-xs text-muted-foreground/80 underline decoration-dotted">{t('card.placeholder')}</span>
                            </Hint>
                        )}
                    </p>
                ) : (
                    <>
                        <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
                            <ArrowDownToLine className="size-3.5" style={{ color: brandColor }} />
                            {t('card.inputCache')}
                            <span className="tabular-nums">{shown.input.toFixed(2)}/{shown.cache_read.toFixed(2)}$</span>
                        </p>

                        <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
                            <ArrowUpFromLine className="size-3.5" style={{ color: brandColor }} />
                            {t('card.outputCache')}
                            <span className="tabular-nums">{shown.output.toFixed(2)}/{shown.cache_write.toFixed(2)}$</span>
                            {placeholder && (
                                <Hint content={t('card.placeholderTip')}>
                                    <span className="ml-1 text-xs text-muted-foreground/80 underline decoration-dotted">{t('card.placeholder')}</span>
                                </Hint>
                            )}
                        </p>
                    </>
                )}
            </div>

            <div
                className={cn(
                    isListLayout
                        // 手机端编辑/删除竖排（每个按钮仍是 44x44 命中区），sm+ 恢复横排原样。
                        ? 'shrink-0 flex flex-col items-center gap-1.5 self-center sm:flex-row sm:gap-2'
                        : 'shrink-0 flex flex-col justify-between self-stretch',
                    (isEditOpen || confirmDelete) && 'invisible pointer-events-none'
                )}
            >
                <DialogTrigger asChild>
                    <button
                        type="button"
                        onClick={handleEditClick}
                        disabled={isEditOpen || confirmDelete}
                        className="h-9 w-9 flex items-center justify-center rounded-lg bg-muted/60 text-muted-foreground transition-colors hover:bg-muted disabled:opacity-50"
                        title={t('card.edit')}
                    >
                        <Pencil className="size-4" />
                    </button>
                </DialogTrigger>

                <motion.button
                    layoutId={deleteLayoutId}
                    type="button"
                    onClick={handleDeleteClick}
                    disabled={isEditOpen || confirmDelete}
                    className="h-9 w-9 flex items-center justify-center rounded-lg bg-destructive/10 text-destructive transition-colors hover:bg-destructive hover:text-destructive-foreground disabled:opacity-50"
                    title={t('card.delete')}
                >
                    <Trash2 className="size-4" />
                </motion.button>
            </div>

            <AnimatePresence>
                {confirmDelete && (
                    <ModelDeleteOverlay
                        layoutId={deleteLayoutId}
                        isPending={deleteModel.isPending}
                        onCancel={handleCancelDelete}
                        onConfirm={handleConfirmDelete}
                    />
                )}
            </AnimatePresence>

            {isEditOpen && (
                <ModelEditOverlay
                    modelName={model.name}
                    brandColor={brandColor}
                    editValues={editValues}
                    isPending={isEditPending}
                    isManual={source === 'manual'}
                    library={model.library ?? null}
                    onRestore={handleRestore}
                    onChange={setEditValues}
                    onCancel={handleCancelEdit}
                    onSave={handleSaveEdit}
                />
            )}
        </Dialog>
        </article>
    );
});
