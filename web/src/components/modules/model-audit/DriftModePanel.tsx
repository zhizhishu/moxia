'use client';

import { useTranslations } from 'next-intl';
import { useQueryClient } from '@tanstack/react-query';
import { useSettingList, useSetSetting } from '@/api/endpoints/setting';
import type { DriftPlanResponse, DriftRepeats } from '@/api/endpoints/model-audit';
import { settingBool } from '@/lib/audit-budget';

const SETTING = 'model_audit_drift_enabled';

export interface DriftModePanelProps {
    repeats: DriftRepeats;
    onRepeatsChange: (repeats: DriftRepeats) => void;
    wantLogprobs: boolean;
    onWantLogprobsChange: (next: boolean) => void;
    plan: DriftPlanResponse | null;
    planLoading: boolean;
    planError: string;
}

export function DriftModePanel(p: DriftModePanelProps) {
    const t = useTranslations('modelAudit.drift');
    const settings = useSettingList();
    const setting = useSetSetting();
    const client = useQueryClient();
    const enabled = settingBool(settings.data?.find(s => s.key === SETTING)?.value, false);
    const plan = !p.planError && p.plan?.repeats === p.repeats && p.plan.want_logprobs === p.wantLogprobs
        ? p.plan : null;
    return (
        <section className="min-w-0 space-y-3 break-words text-sm" aria-label={t('title')}>
            <p>{t('disclaimer')}</p>
            <p className="text-xs text-muted-foreground">{t('manual')}</p>
            <label className="flex min-h-11 items-center gap-2">
                <input type="checkbox" checked={enabled}
                    disabled={!settings.data || settings.isError || setting.isPending}
                    onChange={e => setting.mutate({ key: SETTING, value: String(e.target.checked) }, {
                        onSuccess: () => { void client.invalidateQueries({ queryKey: ['model-audit', 'drift-plan'] }); },
                    })} />
                {t('allow')}
            </label>
            {(!enabled || plan?.enabled === false) && <p className="text-xs text-muted-foreground">{t('disabled')}</p>}
            {settings.error && <p role="alert">{settings.error.message}</p>}
            {setting.error && <p role="alert">{setting.error.message}</p>}
            <fieldset className="flex flex-wrap gap-3">
                <legend className="font-medium">{t('repeats')}</legend>
                {([1, 2] as const).map(n => (
                    <label key={n} className="inline-flex min-h-11 items-center gap-1.5">
                        <input type="radio" name="drift-repeat" checked={p.repeats === n}
                            onChange={() => p.onRepeatsChange(n)} />{t('rounds', { n })}
                    </label>
                ))}
            </fieldset>
            <label className="flex min-h-11 items-center gap-2">
                <input type="checkbox" checked={p.wantLogprobs}
                    onChange={e => p.onWantLogprobsChange(e.target.checked)} />
                {t('requestLog')}
            </label>
            <div aria-live="polite" className="space-y-1 rounded-lg border p-3 text-xs">
                {p.planError ? <p role="alert">{p.planError}</p> : !plan
                    ? <p>{p.planLoading ? t('loading') : t('needPlan')}</p>
                    : <>
                        <p className="font-medium">{t('quote', { calls: plan.planned_calls, seconds: plan.timeout_seconds })}</p>
                        <p>{plan.billing_note}</p>
                        <p className="break-all">{plan.suite_id} · SHA-256: {plan.suite_sha256}</p>
                        {p.wantLogprobs && !plan.logprobs_protocol_supported && <p>{t('unsupported')}</p>}
                    </>}
            </div>
        </section>
    );
}
