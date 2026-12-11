'use client';

import { memo, useCallback, useId, useMemo, useState } from 'react';
import { Pencil, Trash2, ArrowDownToLine, ArrowUpFromLine, Lock, Timer } from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useTranslations } from 'next-intl';
import { useUpdateModel, useDeleteModel, useRestoreModelPrice, type LLMInfo } from '@/api/endpoints/model';
import type { AccessPlan } from '@/api/endpoints/access-plan';
// 方案倍率口径只有一份，由 access-plan 的纯函数算，模型页不复制公式。
import { computePlanModelPricing, formatMultiplier } from '@/components/modules/access-plan/helpers';
import { getModelIcon } from '@/lib/model-icons';
import { toast } from '@/components/common/Toast';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { SafeText } from '@/components/common/SafeText';
import { Dialog, DialogTrigger } from '@/components/ui/dialog';
import { ModelDeleteOverlay, ModelEditOverlay } from './ItemOverlays';
import { INTENT_ROW, IntentActions } from '../../ui/intent-actions';
import { cn } from '@/lib/utils';
import { buildModelUpdatePayload, toPriceEditValues } from './price-edit';
import { displaySource, isZeroPrice, libraryPlaceholder } from './price-sync';
import { Hint } from './price-sync-ui';

interface ModelItemProps {
    model: LLMInfo;
    layout?: 'grid' | 'list';
    /** 方案价预览：只读，null/不传 = 按原价显示。 */
    plan?: AccessPlan | null;
}

// 原价与生效价（列表/网格四处价格对共用）：原价划线、生效价高亮，口径必须一致。
const BASE_PRICE_CLASS = 'tabular-nums';
const BASE_PRICE_STRIKE_CLASS = 'tabular-nums line-through decoration-muted-foreground/50';
const EFFECTIVE_PRICE_CLASS = 'tabular-nums font-semibold text-primary';

export const ModelItem = memo(function ModelItem({ model, layout = 'grid', plan = null }: ModelItemProps) {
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

    // 方案价预览：纯函数 + 只读，不改 model 也不发请求。
    // - 占位行显示的是价库价（后端确实按价库计费），所以倍率套在「正在显示的那份价」上：
    //   直接乘 model 的全 0 token 价会画出「划线 3.00 → 生效 0.00」这种假折扣。
    // - priced=false（计费口径未定价）由纯函数把价格字段原样返回，勾不出任何折扣。
    const pricingBase = placeholder ? { ...model, ...placeholder } : model;
    const preview = computePlanModelPricing(pricingBase, plan);
    const planActive = preview.priced && plan != null && preview.finalMultiplier !== 1;
    // 只在真出预览时取文案：没选方案 / 倍率就是 1.0 的常态渲染不去碰 pricing.* 词条。
    const formulaTip = planActive
        ? t('pricing.formulaTip', {
            default: formatMultiplier(preview.defaultMultiplier),
            model: formatMultiplier(preview.modelMultiplier),
            final: formatMultiplier(preview.finalMultiplier),
        })
        : null;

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
            data-slot="surface"
            className={cn(
                'group relative w-full min-w-0 rounded-3xl border border-border bg-card transition-all duration-300 flex items-center',
                // 手机收紧内边距/间距，把省下的宽度全给模型名和两行价格；sm+ 回到 p-4 gap-3。
                'p-3 gap-2 sm:p-4 sm:gap-3',
                INTENT_ROW,
                (isEditOpen || confirmDelete) && 'z-50'
            )}
        >
        {/* Dialog Root 无 DOM 包裹：把整张卡片内容收进同一个 Radix context，
            编辑按钮用 DialogTrigger asChild，关闭后焦点自动回到触发按钮。 */}
        <Dialog open={isEditOpen} onOpenChange={handleEditOpenChange}>
            {/* 手机 40px、sm+ 52px：外层定尺寸 + 图标 100% 铺满（同日志卡片做法）。
                列表与网格两种模式共用这一个容器：52px 头像在 390 宽的网格卡上把名字/价格挤成一条缝，
                手机统一收到 40px，紧凑但不裁切。 */}
            <div className="size-10 shrink-0 sm:size-[52px] [&_svg]:size-full">
                <ModelAvatar size={52} style={{ width: '100%', height: '100%' }} />
            </div>

            <div className="flex-1 min-w-0 flex flex-col justify-center gap-1.5">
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
                        <TooltipTrigger className='min-w-0 flex-1 text-base font-semibold text-card-foreground leading-tight'>
                            <SafeText value={model.name} className="block" />
                        </TooltipTrigger>
                        <TooltipContent key={model.name}>
                            <SafeText value={model.name} mode="wrap" className="max-w-72" />
                        </TooltipContent>
                    </Tooltip>
                    {planActive && (
                        <Hint content={formulaTip}>
                            <span
                                tabIndex={0}
                                className="inline-flex shrink-0 items-center rounded-full bg-primary/12 px-2 py-0.5 text-[11px] font-semibold tabular-nums text-primary ring-1 ring-primary/25"
                            >
                                {t('pricing.multiplierBadge', { multiplier: formatMultiplier(preview.finalMultiplier) })}
                            </span>
                        </Hint>
                    )}
                </div>

                {source === 'none' ? (
                    <div className="min-w-0">
                        <span className="inline-flex max-w-full items-center rounded-full bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground">{t('card.noPrice')}</span>
                    </div>
                ) : perCallOnly ? (
                    <p className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
                        <Timer className="size-3.5" style={{ color: brandColor }} />
                        {t('card.perCall')}
                        <span className={planActive ? BASE_PRICE_STRIKE_CLASS : BASE_PRICE_CLASS}>${perCall.toFixed(2)}{t('card.perCallUnit')}</span>
                        {planActive && <span className={EFFECTIVE_PRICE_CLASS}>${(preview.per_call ?? 0).toFixed(2)}{t('card.perCallUnit')}</span>}
                    </p>
                ) : isListLayout ? (
                    // 手机端两行（入 / 出 各一行、短标签），sm+ 回到单行 flex 排列；
                    // 不裁剪也不起横滚：条目自己换行，两个价格数字都不会再被裁掉。
                    <p className="flex flex-col gap-0.5 text-xs text-muted-foreground sm:flex-row sm:flex-wrap sm:items-center sm:gap-2 sm:text-sm">
                        <span className="inline-flex flex-wrap items-center gap-1">
                            <ArrowDownToLine className="size-3.5 shrink-0" style={{ color: brandColor }} />
                            <span className="sm:hidden">{t('card.inputCacheShort')}</span>
                            <span className="hidden sm:inline">{t('card.inputCache')}</span>
                            <span className={planActive ? BASE_PRICE_STRIKE_CLASS : BASE_PRICE_CLASS}>{shown.input.toFixed(2)}/{shown.cache_read.toFixed(2)}$</span>
                            {planActive && <span className={EFFECTIVE_PRICE_CLASS}>{preview.input.toFixed(2)}/{preview.cache_read.toFixed(2)}$</span>}
                        </span>
                        <span className="hidden text-muted-foreground/60 sm:inline">|</span>
                        <span className="inline-flex flex-wrap items-center gap-1">
                            <ArrowUpFromLine className="size-3.5 shrink-0" style={{ color: brandColor }} />
                            <span className="sm:hidden">{t('card.outputCacheShort')}</span>
                            <span className="hidden sm:inline">{t('card.outputCache')}</span>
                            <span className={planActive ? BASE_PRICE_STRIKE_CLASS : BASE_PRICE_CLASS}>{shown.output.toFixed(2)}/{shown.cache_write.toFixed(2)}$</span>
                            {planActive && <span className={EFFECTIVE_PRICE_CLASS}>{preview.output.toFixed(2)}/{preview.cache_write.toFixed(2)}$</span>}
                        </span>
                        {placeholder && (
                            <Hint content={t('card.placeholderTip')}>
                                <span className="text-xs text-muted-foreground/80 underline decoration-dotted">{t('card.placeholder')}</span>
                            </Hint>
                        )}
                    </p>
                ) : (
                    <>
                        <p className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
                            <ArrowDownToLine className="size-3.5" style={{ color: brandColor }} />
                            {t('card.inputCache')}
                            <span className={planActive ? BASE_PRICE_STRIKE_CLASS : BASE_PRICE_CLASS}>{shown.input.toFixed(2)}/{shown.cache_read.toFixed(2)}$</span>
                            {planActive && <span className={EFFECTIVE_PRICE_CLASS}>{preview.input.toFixed(2)}/{preview.cache_read.toFixed(2)}$</span>}
                        </p>

                        <p className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
                            <ArrowUpFromLine className="size-3.5" style={{ color: brandColor }} />
                            {t('card.outputCache')}
                            <span className={planActive ? BASE_PRICE_STRIKE_CLASS : BASE_PRICE_CLASS}>{shown.output.toFixed(2)}/{shown.cache_write.toFixed(2)}$</span>
                            {planActive && <span className={EFFECTIVE_PRICE_CLASS}>{preview.output.toFixed(2)}/{preview.cache_write.toFixed(2)}$</span>}
                            {placeholder && (
                                <Hint content={t('card.placeholderTip')}>
                                    <span className="ml-1 text-xs text-muted-foreground/80 underline decoration-dotted">{t('card.placeholder')}</span>
                                </Hint>
                            )}
                        </p>
                    </>
                )}
            </div>

            <IntentActions
                className={cn(
                    isListLayout
                        // 手机端编辑/删除竖排（每个按钮仍是 36x36 命中区），sm+ 恢复横排原样。
                        ? 'shrink-0 flex flex-col items-center gap-1.5 self-center sm:flex-row sm:gap-2'
                        : 'shrink-0 flex flex-col items-center justify-between gap-1.5 self-stretch',
                    (isEditOpen || confirmDelete) && 'invisible pointer-events-none'
                )}
            >
                <DialogTrigger asChild>
                    <button
                        type="button"
                        data-compact="true"
                        onClick={handleEditClick}
                        disabled={isEditOpen || confirmDelete}
                        className="h-9 w-9 flex items-center justify-center rounded-lg border border-raised-border bg-raised text-muted-foreground shadow-raised transition-colors hover:bg-muted disabled:opacity-50"
                        title={t('card.edit')}
                    >
                        <Pencil className="size-4" />
                    </button>
                </DialogTrigger>

                <motion.button
                    layoutId={deleteLayoutId}
                    type="button"
                    data-compact="true"
                    onClick={handleDeleteClick}
                    disabled={isEditOpen || confirmDelete}
                    className="h-9 w-9 flex items-center justify-center rounded-lg bg-destructive/10 text-destructive transition-colors hover:bg-destructive hover:text-destructive-foreground disabled:opacity-50"
                    title={t('card.delete')}
                >
                    <Trash2 className="size-4" />
                </motion.button>
            </IntentActions>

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
