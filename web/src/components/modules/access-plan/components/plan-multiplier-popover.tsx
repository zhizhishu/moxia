'use client';

import { useId, useState } from 'react';
import { AlertTriangle, CircleHelp, Loader2, Save } from 'lucide-react';
import { type AccessPlan, useUpdateAccessPlanBillingRules } from '@/api/endpoints/access-plan';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { apiErrorMessage, formatMultiplier, isValidMultiplier, planTitle, sharedBillingPlanNames } from '../helpers';
import { accessPlanText } from '../text';

// 细节收进 ? 气泡（沿用渠道表单 HelpTip 的写法）：正文只留一句公式，点开才看「只改默认倍率」的说明。
function HelpDot({ text, label }: { text: string; label: string }) {
    return (
        <Tooltip side="top" sideOffset={8}>
            <TooltipTrigger asChild>
                <button
                    type="button"
                    data-compact="true"
                    aria-label={label}
                    className="inline-flex size-6 min-h-0 min-w-0 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:text-foreground"
                >
                    <CircleHelp className="size-3.5" />
                </button>
            </TooltipTrigger>
            <TooltipContent className="max-w-72">{text}</TooltipContent>
        </Tooltip>
    );
}

export function PlanMultiplierPopover({ plan, plans = [] }: { plan: AccessPlan; plans?: AccessPlan[] }) {
    const t = accessPlanText;
    const [open, setOpen] = useState(false);
    const [draft, setDraft] = useState(String(plan.default_multiplier));
    const updateBilling = useUpdateAccessPlanBillingRules();
    const inputId = useId();
    const value = Number(draft);
    const valid = isValidMultiplier(value);
    const sharedNames = sharedBillingPlanNames(plans, plan);
    const changeOpen = (next: boolean) => {
        if (updateBilling.isPending) return;
        if (next) setDraft(String(plan.default_multiplier));
        setOpen(next);
    };
    const save = () => {
        if (!valid || updateBilling.isPending) return;
        updateBilling.mutate({
            access_plan_id: plan.id,
            default_multiplier: value,
            // 这是整表替换接口：快捷修改绝不能清空或重建已有模型规则。
            rules: plan.billing_rules,
        }, {
            onSuccess: () => {
                setOpen(false);
                toast.success(t('toast.billingUpdated'));
            },
            onError: (error) => toast.error(t('toast.billingUpdateFailed'), { description: apiErrorMessage(error) }),
        });
    };

    return (
        <Popover open={open} onOpenChange={changeOpen}>
            <PopoverTrigger asChild>
                <Button
                    type="button"
                    variant="outline"
                    className="h-9 shrink-0 rounded-full border-primary/30 bg-primary/10 px-3 text-primary hover:bg-primary/20 max-sm:min-h-11"
                    aria-label={`${planTitle(plan)} · ${t('billing.quickTitle')}`}
                >
                    {t('billing.quickButton', { multiplier: formatMultiplier(plan.default_multiplier) })}
                </Button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-80 rounded-2xl border-border p-4">
                <form onSubmit={(event) => { event.preventDefault(); save(); }} className="grid gap-4">
                    <div className="min-w-0 space-y-1">
                        <div className="flex min-w-0 items-center gap-1">
                            <h3 className="min-w-0 break-words text-sm font-semibold">{planTitle(plan)}</h3>
                            <HelpDot text={t('billing.quickHint')} label={t('billing.quickHelpLabel')} />
                        </div>
                        <p className="text-xs text-muted-foreground">{t('billing.formula')}</p>
                    </div>
                    <div className="flex flex-wrap gap-2">
                        {[0.5, 0.8, 1, 1.2, 1.5].map((preset) => (
                            <Button
                                key={preset}
                                type="button"
                                size="sm"
                                variant={value === preset ? 'default' : 'outline'}
                                className="rounded-full max-sm:min-h-11"
                                disabled={updateBilling.isPending}
                                onClick={() => setDraft(String(preset))}
                            >
                                {preset.toFixed(1)}×
                            </Button>
                        ))}
                    </div>
                    <div className="grid gap-2">
                        <label htmlFor={inputId} className="text-sm font-medium">{t('billing.defaultMultiplier')}</label>
                        <Input
                            id={inputId}
                            type="number"
                            min="0.0001"
                            step="any"
                            value={draft}
                            disabled={updateBilling.isPending}
                            onChange={(event) => setDraft(event.target.value)}
                            aria-invalid={!valid}
                            aria-describedby={!valid ? `${inputId}-error` : undefined}
                        />
                        {!valid && <p id={`${inputId}-error`} role="alert" className="text-xs text-destructive">{t('billing.invalidMultiplier')}</p>}
                    </div>
                    {sharedNames.length > 0 && (
                        <div role="note" className="flex items-start gap-2 rounded-xl border border-primary/30 bg-primary/10 p-2 text-xs">
                            <AlertTriangle className="size-4 shrink-0 text-primary" />
                            <span>{t('billing.sharedHint', { names: sharedNames.join('、') })}</span>
                        </div>
                    )}
                    <Button type="submit" disabled={!valid || updateBilling.isPending} className="rounded-xl max-sm:min-h-11">
                        {updateBilling.isPending ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        {t('actions.save')}
                    </Button>
                </form>
            </PopoverContent>
        </Popover>
    );
}
