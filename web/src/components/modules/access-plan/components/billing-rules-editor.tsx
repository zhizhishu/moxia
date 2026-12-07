'use client';

import { useEffect, useState } from 'react';
import { AlertTriangle, BadgeDollarSign, Loader2, Plus, Save, Trash2 } from 'lucide-react';
import { type AccessPlan, type AccessPlanBillingRule, useUpdateAccessPlanBillingRules } from '@/api/endpoints/access-plan';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { marketModelName } from '@/lib/model-aliases';
import { sameDraft, shouldResyncDraft } from '../edit-state';
import { apiErrorMessage, isValidMultiplier, sharedBillingPlanNames } from '../helpers';
import { accessPlanText } from '../text';

function billingServerVersion(plan: Pick<AccessPlan, 'id' | 'default_multiplier' | 'billing_rules'>): string {
    return `${plan.id}:${JSON.stringify({ d: plan.default_multiplier, r: plan.billing_rules ?? [] })}`;
}

export function BillingRulesEditor({
    plan,
    plans = [],
    modelNames,
    onDirtyChange,
}: {
    plan: AccessPlan;
    plans?: AccessPlan[];
    modelNames: string[];
    onDirtyChange?: (dirty: boolean) => void;
}) {
    const t = accessPlanText;
    const updateBilling = useUpdateAccessPlanBillingRules();
    const [defaultMultiplier, setDefaultMultiplier] = useState(plan.default_multiplier);
    const [rules, setRules] = useState<AccessPlanBillingRule[]>(plan.billing_rules);
    // baseline = 最近一次和服务器对齐的值；草稿和它不同 = 有没保存的改动。
    const [baseline, setBaseline] = useState(() => ({ defaultMultiplier: plan.default_multiplier, rules: plan.billing_rules }));
    const dirty = !sameDraft({ defaultMultiplier, rules }, baseline);
    // 服务器数据变了（别处保存 / 列表回刷）：只在没改动、没在保存时跟上，绝不冲掉正在改的草稿。
    const serverVersion = billingServerVersion(plan);
    const [syncedVersion, setSyncedVersion] = useState(serverVersion);
    if (shouldResyncDraft(syncedVersion, serverVersion, updateBilling.isPending, dirty)) {
        setSyncedVersion(serverVersion);
        setDefaultMultiplier(plan.default_multiplier);
        setRules(plan.billing_rules);
        setBaseline({ defaultMultiplier: plan.default_multiplier, rules: plan.billing_rules });
    }
    useEffect(() => {
        onDirtyChange?.(dirty);
    }, [dirty, onDirtyChange]);
    const [jsonText, setJsonText] = useState('');
    const modelListId = `access-plan-billing-models-${plan.id}`;

    const addRule = () => {
        setRules((current) => [...current, { model_name: '', multiplier: 1, enabled: true }]);
    };

    const updateRule = (index: number, patch: Partial<AccessPlanBillingRule>) => {
        setRules((current) => current.map((rule, currentIndex) => (
            currentIndex === index ? { ...rule, ...patch } : rule
        )));
    };

    const removeRule = (index: number) => {
        setRules((current) => current.filter((_, currentIndex) => currentIndex !== index));
    };

    const invalidMultiplier = !isValidMultiplier(defaultMultiplier)
        || rules.some((rule) => !isValidMultiplier(rule.multiplier));
    const invalidModelName = rules.some((rule) => rule.model_name.trim().length === 0);
    const invalid = invalidMultiplier || invalidModelName;
    const sharedNames = sharedBillingPlanNames(plans, plan);
    const errorId = `access-plan-billing-error-${plan.id}`;

    const save = () => {
        if (invalid || updateBilling.isPending) return;
        updateBilling.mutate(
            {
                access_plan_id: plan.id,
                default_multiplier: defaultMultiplier,
                rules: rules.map((rule) => ({
                    ...rule,
                    model_name: rule.model_name.trim(),
                    multiplier: rule.multiplier,
                    enabled: rule.enabled ?? true,
                })),
            },
            {
                onSuccess: (data) => {
                    const savedRules = data.billing_rules ?? [];
                    const savedDefault = data.default_multiplier ?? defaultMultiplier;
                    setDefaultMultiplier(savedDefault);
                    setRules(savedRules);
                    setBaseline({ defaultMultiplier: savedDefault, rules: savedRules });
                    setSyncedVersion(billingServerVersion({ id: plan.id, default_multiplier: savedDefault, billing_rules: savedRules }));
                    toast.success(t('toast.billingUpdated'));
                },
                onError: (error) => {
                    toast.error(t('toast.billingUpdateFailed'), { description: apiErrorMessage(error) });
                },
            }
        );
    };


    const fillJSON = () => {
        setJsonText(JSON.stringify({
            default_multiplier: defaultMultiplier,
            rules: rules.map((rule) => ({
                model_name: rule.model_name,
                multiplier: rule.multiplier,
                enabled: rule.enabled ?? true,
            })),
        }, null, 2));
    };

    const applyJSON = () => {
        try {
            const parsed = JSON.parse(jsonText) as {
                default_multiplier?: unknown;
                rules?: Array<Partial<AccessPlanBillingRule>>;
            } | Array<Partial<AccessPlanBillingRule>>;
            const nextDefault = Array.isArray(parsed)
                ? defaultMultiplier
                : Number(parsed.default_multiplier ?? defaultMultiplier);
            const rawRules = Array.isArray(parsed) ? parsed : parsed.rules;
            if (!Array.isArray(rawRules)) throw new Error('rules must be an array');
            const nextRules = rawRules.map((rule) => ({
                model_name: String(rule.model_name ?? '').trim(),
                multiplier: Number(rule.multiplier),
                enabled: rule.enabled ?? true,
            }));
            if (!isValidMultiplier(nextDefault) || nextRules.some((rule) => !isValidMultiplier(rule.multiplier))) {
                throw new Error(t('billing.invalidMultiplier'));
            }
            setDefaultMultiplier(nextDefault);
            setRules(nextRules);
            toast.success(t('toast.jsonApplied'));
        } catch (error) {
            toast.error(t('toast.jsonInvalid'), { description: error instanceof Error ? error.message : String(error) });
        }
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-4">
            <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
                <h3 className="flex items-center gap-2 text-base font-semibold">
                    <BadgeDollarSign className="size-5" />
                    {t('billing.title')}
                </h3>
                <div className="flex items-center gap-2">
                    <Button type="button" variant="outline" className="rounded-xl" onClick={addRule}>
                        <Plus className="size-4" />
                        <span className="min-w-0 truncate">{t('actions.add')}</span>
                    </Button>
                    <Button
                        type="button"
                        className="rounded-xl"
                        disabled={invalid || updateBilling.isPending}
                        onClick={save}
                    >
                        {updateBilling.isPending ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        <span className="min-w-0 truncate">{t('actions.save')}</span>
                    </Button>
                </div>
            </div>

            <p className="mb-4 text-xs text-muted-foreground">{t('billing.formula')}</p>
            {sharedNames.length > 0 && (
                <div role="note" className="mb-4 flex items-start gap-2 rounded-xl border border-primary/30 bg-primary/10 p-4 text-sm text-foreground">
                    <AlertTriangle className="mt-1 size-4 shrink-0 text-primary" />
                    <span>{t('billing.sharedHint', { names: sharedNames.join('、') })}</span>
                </div>
            )}
            {invalid && (
                <p id={errorId} role="alert" className="mb-4 text-sm text-destructive">
                    {t(invalidMultiplier ? 'billing.invalidMultiplier' : 'billing.invalidModelName')}
                </p>
            )}
            <label className="mb-4 grid gap-1 text-xs text-muted-foreground md:max-w-xs">
                {t('billing.defaultMultiplier')}
                <Input
                    type="number"
                    step="any"
                    min="0.0001"
                    value={Number.isFinite(defaultMultiplier) ? defaultMultiplier : ''}
                    onChange={(event) => setDefaultMultiplier(event.target.valueAsNumber)}
                    aria-invalid={!isValidMultiplier(defaultMultiplier)}
                    aria-describedby={invalidMultiplier ? errorId : undefined}
                    className="rounded-xl"
                />
            </label>

            <div className="mb-4 grid gap-2 rounded-2xl border border-border/70 bg-muted/20 p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="text-sm font-medium text-card-foreground">{t('billing.jsonTitle')}</div>
                    <div className="flex flex-wrap gap-2">
                        <Button type="button" variant="outline" size="sm" className="rounded-xl" onClick={fillJSON}>
                            <span className="min-w-0 truncate">{t('billing.jsonCopy')}</span>
                        </Button>
                        <Button type="button" variant="outline" size="sm" className="rounded-xl" onClick={applyJSON} disabled={jsonText.trim().length === 0}>
                            <span className="min-w-0 truncate">{t('billing.jsonApply')}</span>
                        </Button>
                    </div>
                </div>
                <textarea
                    value={jsonText}
                    onChange={(event) => setJsonText(event.target.value)}
                    placeholder={t('billing.jsonPlaceholder')}
                    className="min-h-28 rounded-xl border border-input bg-background px-3 py-2 font-mono text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                />
            </div>


            <datalist id={modelListId}>
                {modelNames.map((model) => <option key={model} value={model} />)}
            </datalist>

            <div className="space-y-2">
                {rules.length === 0 ? (
                    <div className="rounded-2xl border border-dashed border-border px-4 py-8 text-center text-sm text-muted-foreground">
                        {t('billing.empty')}
                    </div>
                ) : rules.map((rule, index) => (
                    <div
                        key={`${rule.id ?? 'new'}-${index}`}
                        className="grid gap-2 rounded-2xl border border-border bg-muted/20 p-3 md:grid-cols-[1fr_120px_auto_auto] md:items-center"
                    >
                        <div className="grid min-w-0 gap-1">
                            <Input
                                value={rule.model_name}
                                list={modelListId}
                                onChange={(event) => updateRule(index, { model_name: event.target.value })}
                                placeholder={t('billing.modelName')}
                                className="rounded-xl"
                            />
                            {rule.model_name.trim() && marketModelName(rule.model_name) !== rule.model_name.trim() && (
                                <div className="truncate text-[11px] text-muted-foreground" title={rule.model_name.trim()}>
                                    {marketModelName(rule.model_name)}
                                </div>
                            )}
                        </div>
                        <Input
                            type="number"
                            step="any"
                            min="0.0001"
                            value={Number.isFinite(rule.multiplier) ? rule.multiplier : ''}
                            onChange={(event) => updateRule(index, { multiplier: event.target.valueAsNumber })}
                            aria-invalid={!isValidMultiplier(rule.multiplier)}
                            aria-describedby={invalidMultiplier ? errorId : undefined}
                            aria-label={t('billing.multiplier')}
                            placeholder={t('billing.multiplier')}
                            className="rounded-xl"
                        />
                        <label className="flex items-center gap-2 text-xs text-muted-foreground">
                            <Switch
                                checked={rule.enabled ?? true}
                                onCheckedChange={(enabled) => updateRule(index, { enabled })}
                            />
                            {t('status.enabled')}
                        </label>
                        <Button
                            type="button"
                            variant="ghost"
                            size="icon"
                            className="rounded-xl text-muted-foreground hover:text-destructive"
                            onClick={() => removeRule(index)}
                            aria-label={t('actions.delete')}
                        >
                            <Trash2 className="size-4" />
                        </Button>
                    </div>
                ))}
            </div>
        </div>
    );
}
