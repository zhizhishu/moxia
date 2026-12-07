import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import type { FormContext } from './types';

export function renderReliabilitySections({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const breakerBlock = (
        <>
            <div className="rounded-xl border border-border bg-background/70 p-3">
                <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                        <div className="text-xs font-semibold text-card-foreground">{t('disableCircuitBreaker')}</div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('disableCircuitBreakerHint')}</p>
                    </div>
                    <label className="inline-flex shrink-0 items-center gap-2 rounded-lg border border-border bg-muted/30 px-2 py-1.5 text-xs text-muted-foreground">
                        <Switch
                            checked={formData.disable_circuit_breaker}
                            onCheckedChange={(checked) => onFormDataChange({ ...formData, disable_circuit_breaker: checked })}
                            aria-label={t('disableCircuitBreaker')}
                        />
                        <span>{formData.disable_circuit_breaker ? t('disableCircuitBreakerOn') : t('disableCircuitBreakerOff')}</span>
                    </label>
                </div>
            </div>
        </>
    );
    const probeBlock = (
        <>
            <div className="rounded-xl border border-border bg-background/70 p-3">
                <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                        <div className="text-xs font-semibold text-card-foreground">{t('probeCardTitle')}</div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('probeCardHint')}</p>
                    </div>
                    <label className="inline-flex shrink-0 items-center gap-2 rounded-lg border border-border bg-muted/30 px-2 py-1.5 text-xs text-muted-foreground">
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
