import type { CSSProperties } from 'react';
import { useChannelRPMs, channelRPMOf } from '@/api/endpoints/channel';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';
import { HelpTip } from './SectionPrimitives';
import type { FormContext } from './types';

export function useSchedulingSections({ formData, onFormDataChange, channelId, t, idPrefix, isMobile }: FormContext) {
    const channelRpmQuery = useChannelRPMs(channelId && channelId > 0 ? [channelId] : []);
    const channelCurrentRpm = channelRPMOf(channelRpmQuery.data, channelId ?? 0);
    const gateMaxConcurrent = formData.max_concurrent ?? 0;
    const gateRpmLimit = formData.rpm_limit ?? 0;
    const gateQueueSize = formData.queue_size ?? 0;
    const gateQueueWaitSec = (formData.queue_timeout_ms ?? 0) / 1000;
    const gateQueuing = gateQueueSize > 0;
    const gateMaxSummary = gateMaxConcurrent > 0 ? t('gateMaxPhrase', { n: gateMaxConcurrent }) : t('gateUnlimited');
    const gateRpmSummary = gateRpmLimit > 0 ? t('gateRpmPhrase', { n: gateRpmLimit }) : t('gateUnlimited');
    const gateWhenFullSummary = gateQueuing
        ? t('gateSummaryQueue', { size: gateQueueSize, wait: gateQueueWaitSec > 0 ? gateQueueWaitSec : 3 })
        : t('gateSummaryReject');
    const gateCard = (
        <div
            className={cn('space-y-4', !isMobile && 'rounded-2xl bg-surface-region p-4')}
            data-slot={isMobile ? undefined : 'region'}
        >
            <div className="text-sm font-medium text-card-foreground">{t('gateTitle')}</div>
            <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                <div className="space-y-2">
                    <label htmlFor={`${idPrefix}-max-concurrent`} className="text-sm font-medium text-card-foreground">
                        {t('gateMaxConcurrent')}
                    </label>
                    <Input
                        className='rounded-xl'
                        placeholder={t('gateZeroUnlimited')}
                        id={`${idPrefix}-max-concurrent`}
                        type="number"
                        inputMode="numeric"
                        min={0}
                        step={1}
                        value={String(formData.max_concurrent ?? 0)}
                        onChange={(event) => {
                            const n = Number.parseInt(event.target.value, 10);
                            const max = Number.isFinite(n) && n > 0 ? n : 0;
                            onFormDataChange(max > 0
                                ? { ...formData, max_concurrent: max }
                                : { ...formData, max_concurrent: max, queue_size: 0 });
                        }}
                    />
                </div>
                <div className="space-y-2">
                    <label htmlFor={`${idPrefix}-rpm-limit`} className="flex items-center gap-1 text-sm font-medium text-card-foreground">
                        RPM
                        <HelpTip text={t('gateRpm')} label="RPM" />
                    </label>
                    <Input
                        className='rounded-xl'
                        placeholder={t('gateZeroUnlimited')}
                        id={`${idPrefix}-rpm-limit`}
                        type="number"
                        inputMode="numeric"
                        min={0}
                        step={1}
                        value={String(formData.rpm_limit ?? 0)}
                        onChange={(event) => {
                            const n = Number.parseInt(event.target.value, 10);
                            onFormDataChange({ ...formData, rpm_limit: Number.isFinite(n) && n > 0 ? n : 0 });
                        }}
                    />
                    {channelId != null && channelId > 0 && (
                        <p className="text-xs text-muted-foreground" title={t('gateCurrentRpmTip')}>
                            {gateRpmLimit > 0
                                ? t('gateCurrentRpmOfLimit', { n: channelCurrentRpm, limit: gateRpmLimit })
                                : t('gateCurrentRpm', { n: channelCurrentRpm })}
                        </p>
                    )}
                </div>
                <div className="space-y-2">
                    <label htmlFor={`${idPrefix}-tpm-limit`} className="flex items-center gap-1 text-sm font-medium text-card-foreground">
                        TPM
                        <HelpTip text={t('gateTpm')} label="TPM" />
                    </label>
                    <Input
                        className='rounded-xl'
                        placeholder={t('gateZeroUnlimited')}
                        id={`${idPrefix}-tpm-limit`}
                        type="number"
                        inputMode="numeric"
                        min={0}
                        step={1}
                        value={String(formData.tpm_limit ?? 0)}
                        onChange={(event) => {
                            const n = Number.parseInt(event.target.value, 10);
                            onFormDataChange({ ...formData, tpm_limit: Number.isFinite(n) && n > 0 ? n : 0 });
                        }}
                    />
                </div>
            </div>
            <div className="space-y-2">
                <div className="text-sm font-medium text-card-foreground">{t('gateWhenFull')}</div>
                <div
                    role="radiogroup"
                    aria-label={t('gateWhenFull')}
                    data-slot="seg-glide"
                    style={{ '--seg-n': 2, '--seg-i': gateQueuing ? 1 : 0, '--seg-radius': '0.5rem' } as CSSProperties}
                    className="inline-grid min-h-11 max-w-full grid-flow-col auto-cols-fr overflow-x-auto rounded-xl bg-muted p-1 text-xs"
                >
                    <span aria-hidden="true" data-seg-pill="" />
                    <button
                        type="button"
                        role="radio"
                        aria-checked={!gateQueuing}
                        onClick={() => onFormDataChange({ ...formData, queue_size: 0 })}
                        className={cn(
                            'relative min-h-11 rounded-lg px-3 transition-colors',
                            gateQueuing ? 'text-muted-foreground hover:text-foreground' : 'font-medium text-foreground',
                        )}
                    >
                        {t('gateFullReject')}
                    </button>
                    <button
                        type="button"
                        role="radio"
                        aria-checked={gateQueuing}
                        disabled={gateMaxConcurrent <= 0}
                        title={gateMaxConcurrent <= 0 ? t('gateQueueNeedsLimit') : undefined}
                        onClick={() => onFormDataChange({ ...formData, queue_size: gateQueueSize > 0 ? gateQueueSize : 5 })}
                        className={cn(
                            'relative min-h-11 rounded-lg px-3 transition-colors',
                            gateQueuing ? 'font-medium text-foreground' : 'text-muted-foreground hover:text-foreground',
                            gateMaxConcurrent <= 0 && 'cursor-not-allowed opacity-50',
                        )}
                    >
                        {t('gateFullQueue')}
                    </button>
                </div>
            </div>
            {gateQueuing && (
                <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-queue-size`} className="text-sm font-medium text-card-foreground">
                            {t('gateQueueSize')}
                        </label>
                        <Input
                            className='rounded-xl'
                            id={`${idPrefix}-queue-size`}
                            type="number"
                            inputMode="numeric"
                            min={0}
                            step={1}
                            value={String(formData.queue_size ?? 0)}
                            onChange={(event) => {
                                const n = Number.parseInt(event.target.value, 10);
                                onFormDataChange({ ...formData, queue_size: Number.isFinite(n) && n > 0 ? n : 0 });
                            }}
                        />
                    </div>
                    <div className="space-y-2">
                        <label htmlFor={`${idPrefix}-queue-wait`} className="text-sm font-medium text-card-foreground">
                            {t('gateQueueWait')}
                        </label>
                        <Input
                            className='rounded-xl'
                            id={`${idPrefix}-queue-wait`}
                            type="number"
                            inputMode="decimal"
                            min={0}
                            step={0.001}
                            value={String((formData.queue_timeout_ms ?? 0) / 1000)}
                            onChange={(event) => {
                                const seconds = Number.parseFloat(event.target.value);
                                onFormDataChange({ ...formData, queue_timeout_ms: Number.isFinite(seconds) ? Math.round(seconds * 1000) : 0 });
                            }}
                        />
                        <p className="text-xs text-muted-foreground">{t('gateQueueWaitHint')}</p>
                    </div>
                </div>
            )}
            {(gateMaxConcurrent > 0 || gateRpmLimit > 0) && (
                <p className="text-xs text-muted-foreground">
                    {t('gateSummaryLine', { max: gateMaxSummary, rpm: gateRpmSummary, full: gateWhenFullSummary })}
                </p>
            )}
        </div>
    );
    const raceField = (
        <div className="space-y-2">
            <div className="flex min-w-0 items-start gap-3">
                <Switch
                    id={`${idPrefix}-race-mode`}
                    checked={formData.race_mode ?? false}
                    onCheckedChange={(checked) => onFormDataChange({ ...formData, race_mode: checked })}
                />
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-1 text-sm font-medium text-card-foreground">
                        <label htmlFor={`${idPrefix}-race-mode`}>{t('raceMode')}</label>
                        <HelpTip text={t('raceModeTip')} label={t('raceMode')} />
                    </div>
                </div>
            </div>
            {(formData.race_mode ?? false) && (
                <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                    <div className="min-h-0 min-w-0 overflow-hidden -m-1 p-1">
                        <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 lg:[&>*]:col-span-6">
                            <div className="space-y-2">
                                <label htmlFor={`${idPrefix}-race-key-concurrency`} className="text-sm font-medium text-card-foreground">
                                    {t('raceKeyConcurrency')}
                                </label>
                                <Input
                                    className='rounded-xl'
                                    id={`${idPrefix}-race-key-concurrency`}
                                    type="number"
                                    inputMode="numeric"
                                    min={2}
                                    max={5}
                                    step={1}
                                    value={String(formData.race_key_concurrency ?? 2)}
                                    onChange={(event) => {
                                        const n = Number.parseInt(event.target.value, 10);
                                        onFormDataChange({ ...formData, race_key_concurrency: Number.isFinite(n) ? Math.min(5, Math.max(2, n)) : 2 });
                                    }}
                                />
                                <p className="text-xs text-muted-foreground">{t('raceKeyConcurrencyHint')}</p>
                            </div>
                            <div className="space-y-2">
                                <label htmlFor={`${idPrefix}-race-delay-ms`} className="text-sm font-medium text-card-foreground">
                                    {t('raceDelayMs')}
                                </label>
                                <Input
                                    className='rounded-xl'
                                    id={`${idPrefix}-race-delay-ms`}
                                    type="number"
                                    inputMode="numeric"
                                    min={0}
                                    max={5000}
                                    step={50}
                                    value={String(formData.race_delay_ms ?? 0)}
                                    onChange={(event) => {
                                        const n = Number.parseInt(event.target.value, 10);
                                        onFormDataChange({ ...formData, race_delay_ms: Number.isFinite(n) ? Math.min(5000, Math.max(0, n)) : 0 });
                                    }}
                                />
                                <p className="text-xs text-muted-foreground">{t('raceDelayMsHint')}</p>
                            </div>
                        </div>
                    </div>
                </div>
            )}
        </div>
    );
    return { gateCard, raceField };
}
