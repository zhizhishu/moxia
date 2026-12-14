import { Input } from '@/components/ui/input';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { channelProtectionFields } from '../channel-utils';
import { Switch } from '@/components/ui/switch';
import type { FormContext } from './types';

export function renderReliabilitySections({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const { circuit_mode, max_rest_seconds } = channelProtectionFields(formData);
    const breakerBlock = (
        <section className="min-w-0 space-y-2">
            <h4 className="text-sm font-medium">{t('protection.title')}</h4>
            <Seg<'standard' | 'gentle' | 'direct'> glide value={circuit_mode} className="w-full" itemClassName="min-w-0 whitespace-normal px-0 text-xs leading-tight"
                options={(['standard', 'gentle', 'direct'] as const).map((value) => ({ value, label: t('protection.' + value) }))}
                onChange={(mode) => onFormDataChange({ ...formData, circuit_mode: mode, disable_circuit_breaker: mode !== 'standard' })} />
            <p className="text-xs text-muted-foreground">{t('protection.' + circuit_mode + 'Hint')}</p>
            {circuit_mode !== 'direct' && <>
                <h4 className="pt-2 text-sm font-medium">{t('protection.cap')}</h4>
                <Seg glide value={String(max_rest_seconds)} className="w-full" itemClassName="min-w-0 whitespace-normal px-0 text-xs leading-tight"
                    options={[120, 300, 900, 0].map((seconds) => ({
                        value: String(seconds), label: seconds ? t('protection.minutes', { n: seconds / 60 }) : t('protection.default'),
                    }))}
                    onChange={(value) => onFormDataChange({ ...formData, max_rest_seconds: Number(value) })} />
                <p className="text-xs text-muted-foreground">{t('protection.capHint')}</p>
            </>}
        </section>
    );
    const probeBlock = (
        <>
            <div className="rounded-2xl bg-background p-4">
                <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                        <div className="text-xs font-semibold text-card-foreground">{t('probeCardTitle')}</div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('probeCardHint')}</p>
                    </div>
                    <label className="inline-flex shrink-0 items-center gap-2 rounded-lg px-2 py-1.5 text-xs text-muted-foreground">
                        <Switch
                            checked={formData.probe_enabled}
                            onCheckedChange={(checked) => onFormDataChange({ ...formData, probe_enabled: checked })}
                            aria-label={t('probeCardTitle')}
                        />
                        <span>{formData.probe_enabled ? t('probeEnabledOn') : t('probeEnabledOff')}</span>
                    </label>
                </div>
                <div className="mt-3 grid grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-probe-daily-cap`} className="text-sm font-medium text-card-foreground">{t('probeDailyCap')}</label>
                        <Input
                            className="rounded-xl"
                            id={`${idPrefix}-probe-daily-cap`}
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            value={String(formData.probe_daily_cap ?? 0)}
                            onChange={(event) => {
                                const n = Number.parseInt(event.target.value, 10);
                                onFormDataChange({ ...formData, probe_daily_cap: Number.isFinite(n) ? Math.min(100000, Math.max(0, n)) : 0 });
                            }}
                        />
                        <p className="text-xs text-muted-foreground">{t('probeDailyCapHint')}</p>
                    </div>
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-probe-max-failures`} className="text-sm font-medium text-card-foreground">{t('probeMaxFailures')}</label>
                        <Input
                            className="rounded-xl"
                            id={`${idPrefix}-probe-max-failures`}
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            value={String(formData.probe_max_failures ?? 0)}
                            onChange={(event) => {
                                const n = Number.parseInt(event.target.value, 10);
                                onFormDataChange({ ...formData, probe_max_failures: Number.isFinite(n) ? Math.min(100, Math.max(0, n)) : 0 });
                            }}
                        />
                        <p className="text-xs text-muted-foreground">{t('probeMaxFailuresHint')}</p>
                    </div>
                    <div className="space-y-2 md:col-span-8 lg:col-span-12">
                        <label htmlFor={`${idPrefix}-probe-model`} className="text-sm font-medium text-card-foreground">{t('probeModel')}</label>
                        <Input
                            className="rounded-xl" id={`${idPrefix}-probe-model`} type="text"
                            value={formData.probe_model ?? ''}
                            onChange={(e) => onFormDataChange({ ...formData, probe_model: e.target.value })}
                        />
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('probeModelHint')}</p>
                    </div>
                </div>
            </div>
        </>
    );
    return { breakerBlock, probeBlock };
}
