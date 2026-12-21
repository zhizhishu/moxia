'use client';

import { useTranslations } from 'next-intl';
import { useQueryClient } from '@tanstack/react-query';
import { useSettingList, useSetSetting } from '@/api/endpoints/setting';
import type { DriftPlanResponse, DriftRepeats } from '@/api/endpoints/model-audit';
import { Switch } from '@/components/ui/switch';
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
        <section className="min-w-0 rounded-2xl bg-surface-region p-4 space-y-4 break-words text-sm" aria-label={t('title')}>
            <div className="flex min-h-11 items-center justify-between gap-4">
                <div className="min-w-0 space-y-1">
                    <p className="font-medium">{t('allow')}</p>
                    {(!enabled || plan?.enabled === false) &&
                        <p className="text-xs text-muted-foreground">{t('disabled')}</p>}
                </div>
                <Switch checked={enabled} disabled={!settings.data || settings.isError || setting.isPending}
                    onCheckedChange={(checked) => setting.mutate({ key: SETTING, value: String(checked) }, {
                        onSuccess: () => { void client.invalidateQueries({ queryKey: ['model-audit', 'drift-plan'] }); },
                    })} aria-label={t('allow')} className="shrink-0" />
            </div>
            {settings.error && <p role="alert">{settings.error.message}</p>}
            {setting.error && <p role="alert">{setting.error.message}</p>}
            <div className="space-y-2">
                <p className="font-medium">{t('repeats')}</p>
                <div role="group" aria-label={t('repeats')} className="grid grid-cols-2 gap-1 rounded-xl bg-muted p-1">
                    {([1, 2] as const).map(n => (
                        <button key={n} type="button" aria-pressed={p.repeats === n} onClick={() => p.onRepeatsChange(n)}
                            className={`min-h-11 md:min-h-8 rounded-lg px-3 py-2 text-xs font-medium transition-colors ${
                                p.repeats === n ? 'bg-card font-semibold text-primary shadow-sm' : 'text-muted-foreground'
                            }`}>
                            {t('rounds', { n })}
                        </button>
                    ))}
                </div>
            </div>
            <div className="flex min-h-11 items-start justify-between gap-4">
                <div className="min-w-0 space-y-1">
                    <p className="font-medium">{t('requestLog')}</p>
                    <p className="text-xs leading-relaxed text-muted-foreground">{t('requestLogHint')}</p>
                </div>
                <Switch checked={p.wantLogprobs} onCheckedChange={p.onWantLogprobsChange}
                    aria-label={t('requestLog')} className="mt-1 shrink-0" />
            </div>
            <div aria-live="polite" className="space-y-1 text-xs text-muted-foreground">
                {p.planError ? <p role="alert">{p.planError}</p> : !plan
                    ? <p>{p.planLoading ? t('loading') : t('needPlan')}</p>
                    : <>
                        <p className="flex items-baseline gap-2">
                            <span className="font-medium">{t('quote', { calls: plan.planned_calls, seconds: plan.timeout_seconds })}</span>
                            <span role="img" aria-label={`${t('suiteHashLabel')}: ${plan.suite_id} · SHA-256: ${plan.suite_sha256}`}
                                title={`${t('suiteHashLabel')}: ${plan.suite_id} · SHA-256: ${plan.suite_sha256}`}>ⓘ</span>
                        </p>
                        {p.wantLogprobs && !plan.logprobs_protocol_supported && <p>{t('unsupported')}</p>}
                    </>}
            </div>
        </section>
    );
}
