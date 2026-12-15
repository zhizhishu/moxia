import { Check } from 'lucide-react';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { cn } from '@/lib/utils';
import { normalizePlanIds, sortAccessPlansForDisplay } from '../channel-plan-utils';
import type { FormContext } from './types';

/**
 * 渠道 × 方案多选：勾掉哪些档位能用这条渠道。
 *
 * 表单里的 access_plan_ids 恒为「正整数、去重、数值升序」（normalizePlanIds 的口径）：勾选顺序不影响
 * 保存时的列表比较，清单里暂时看不到的已绑定 ID 也不会被顺手解绑。方案显示顺序（sort → id）只用来排按钮。
 */
export function useAccessPlansField({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const { data: plans, isLoading } = useAccessPlanList();
    const orderedPlans = sortAccessPlansForDisplay(plans ?? []);
    const selectedIds = normalizePlanIds(formData.access_plan_ids);
    const applySelection = (ids: number[]) => onFormDataChange({ ...formData, access_plan_ids: normalizePlanIds(ids) });
    const labelId = `${idPrefix}-access-plans`;
    const accessPlansField = (
        <div className="space-y-2">
            <div className="flex min-w-0 items-center justify-between gap-2">
                <span id={labelId} className="min-w-0 text-sm font-medium text-card-foreground">{t('accessPlans')}</span>
                {orderedPlans.length > 0 && (
                    <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                        {selectedIds.length > 0 ? t('accessPlansCount', { count: selectedIds.length }) : t('accessPlansUnbound')}
                    </span>
                )}
            </div>
            {orderedPlans.length > 0 ? (
                <div role="group" aria-labelledby={labelId} className="flex flex-wrap gap-2">
                    {orderedPlans.map((plan) => {
                        const name = plan.display_name?.trim() || plan.slug || `#${plan.id}`;
                        const selected = selectedIds.includes(plan.id);
                        return (
                            <button
                                key={plan.id}
                                type="button"
                                aria-pressed={selected}
                                title={name}
                                onClick={() => applySelection(selected
                                    ? selectedIds.filter((id) => id !== plan.id)
                                    : [...selectedIds, plan.id])}
                                className={cn(
                                    'inline-flex min-w-0 max-w-full items-center gap-2 rounded-xl border px-3 py-2 text-xs transition-colors',
                                    selected
                                        ? 'border-primary/40 bg-primary/10 font-medium text-foreground'
                                        : 'border-border bg-transparent text-muted-foreground hover:bg-muted/40 hover:text-foreground',
                                )}
                            >
                                {selected && <Check className="size-3.5 shrink-0" />}
                                <span className="min-w-0 truncate">{name}</span>
                            </button>
                        );
                    })}
                </div>
            ) : isLoading ? null : (
                <p className="text-xs text-muted-foreground">{t('accessPlansEmpty')}</p>
            )}
        </div>
    );
    return { accessPlansField, plans: orderedPlans, plansLoaded: !isLoading && Array.isArray(plans) };
}
