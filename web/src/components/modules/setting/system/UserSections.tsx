import { AlertTriangle, Gift } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { SettingKey } from '@/api/endpoints/setting';
import { normalizeUpstreamErrorBodyMode } from '../../../../lib/upstream-error-mode';
import { SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

export function renderUserSections(context: SystemContext) {
    const { t, className, handleSave, checkInEnabled, handleCheckInEnabledChange,
        checkInRewardMode, setCheckInRewardMode, initialCheckInRewardMode,
        checkInRewardAmount, setCheckInRewardAmount, initialCheckInRewardAmount,
        checkInRewardMin, setCheckInRewardMin, initialCheckInRewardMin,
        checkInRewardMax, setCheckInRewardMax, initialCheckInRewardMax,
        upstreamErrorStatusPassthrough, handleUpstreamErrorStatusPassthroughChange,
        upstreamErrorPublicCode, setUpstreamErrorPublicCode, initialUpstreamErrorPublicCode,
        upstreamErrorBodyMode, setUpstreamErrorBodyMode, initialUpstreamErrorBodyMode,
        upstreamErrorCustomMessage, setUpstreamErrorCustomMessage, initialUpstreamErrorCustomMessage } = context;
    const checkInCard = (
        <SystemCard key="checkIn" icon={Gift} title={t('checkIn.title')} className={className}>
            <div className="flex items-center justify-between gap-4">
                <span className="min-w-0 text-sm font-medium">{t('checkIn.enabled')}</span>
                <Switch
                    checked={checkInEnabled}
                    onCheckedChange={handleCheckInEnabledChange}
                    aria-label={t('checkIn.enabled')}
                    className="shrink-0"
                />
            </div>
            <p className="-mt-3 text-xs leading-5 text-muted-foreground">{t('checkIn.hint')}</p>
            <div className="grid gap-1.5">
                <span className="text-xs text-muted-foreground">{t('checkIn.rewardMode')}</span>
                <select
                    value={checkInRewardMode}
                    onChange={(event) => {
                        const value = event.target.value;
                        setCheckInRewardMode(value);
                        handleSave(SettingKey.CheckInRewardMode, value, initialCheckInRewardMode.current);
                    }}
                    aria-label={t('checkIn.rewardMode')}
                    className="h-9 w-full min-w-0 rounded-xl border border-input bg-background px-3 text-sm text-foreground"
                >
                    <option value="fixed">{t('checkIn.fixed')}</option>
                    <option value="random">{t('checkIn.random')}</option>
                </select>
            </div>
            <div className="grid gap-1.5">
                <span className="text-xs text-muted-foreground">{t('checkIn.fixed')}</span>
                <Input
                    type="number"
                    min="0"
                    value={checkInRewardAmount}
                    onChange={(event) => setCheckInRewardAmount(event.target.value)}
                    onBlur={() => handleSave(SettingKey.CheckInRewardAmount, checkInRewardAmount, initialCheckInRewardAmount.current)}
                    placeholder={t('checkIn.amountPlaceholder')}
                    disabled={checkInRewardMode !== 'fixed'}
                    className="rounded-xl"
                />
            </div>
            <div className="grid gap-1.5">
                <span className="text-xs text-muted-foreground">{t('checkIn.randomRange')}</span>
                <div className="grid min-w-0 grid-cols-2 gap-2">
                    <Input
                        type="number"
                        min="0"
                        value={checkInRewardMin}
                        onChange={(event) => setCheckInRewardMin(event.target.value)}
                        onBlur={() => handleSave(SettingKey.CheckInRewardMin, checkInRewardMin, initialCheckInRewardMin.current)}
                        placeholder={t('checkIn.minPlaceholder')}
                        disabled={checkInRewardMode !== 'random'}
                        className="rounded-xl"
                    />
                    <Input
                        type="number"
                        min="0"
                        value={checkInRewardMax}
                        onChange={(event) => setCheckInRewardMax(event.target.value)}
                        onBlur={() => handleSave(SettingKey.CheckInRewardMax, checkInRewardMax, initialCheckInRewardMax.current)}
                        placeholder={t('checkIn.maxPlaceholder')}
                        disabled={checkInRewardMode !== 'random'}
                        className="rounded-xl"
                    />
                </div>
            </div>
        </SystemCard>
    );
    const upstreamErrorCard = (
        <SystemCard key="upstreamError" icon={AlertTriangle} title={t('upstreamError.title')} className={className}>
            <p className="-mt-3 text-xs leading-5 text-muted-foreground">{t('upstreamError.hint')}</p>
            <div className="flex items-center justify-between gap-4">
                <span className="min-w-0 text-sm font-medium">{t('upstreamError.statusPassthrough')}</span>
                <Switch
                    checked={upstreamErrorStatusPassthrough}
                    onCheckedChange={handleUpstreamErrorStatusPassthroughChange}
                    aria-label={t('upstreamError.statusPassthrough')}
                    className="shrink-0"
                />
            </div>
            <div className="grid gap-1.5">
                <span className="text-xs text-muted-foreground">{t('upstreamError.publicCode')}</span>
                <Input
                    value={upstreamErrorPublicCode}
                    onChange={(event) => setUpstreamErrorPublicCode(event.target.value)}
                    onBlur={() => handleSave(SettingKey.UpstreamErrorPublicCode, upstreamErrorPublicCode, initialUpstreamErrorPublicCode.current)}
                    placeholder={t('upstreamError.publicCodePlaceholder')}
                    aria-label={t('upstreamError.publicCode')}
                    className="rounded-xl"
                />
            </div>
            <div className="grid gap-1.5">
                <span className="text-xs text-muted-foreground">{t('upstreamError.bodyMode')}</span>
                <div className="grid gap-2 sm:grid-cols-[180px_minmax(0,1fr)]">
                    <select
                        value={upstreamErrorBodyMode}
                        onChange={(event) => {
                            // 旧 octopus_standard 一律写回新值 moxia_standard（后端两种都认）。
                            const value = normalizeUpstreamErrorBodyMode(event.target.value);
                            setUpstreamErrorBodyMode(value);
                            handleSave(SettingKey.UpstreamErrorBodyMode, value, initialUpstreamErrorBodyMode.current);
                        }}
                        aria-label={t('upstreamError.bodyMode')}
                        className="h-9 w-full min-w-0 rounded-xl border border-input bg-background px-3 text-sm text-foreground"
                    >
                        <option value="redacted_upstream">{t('upstreamError.redacted')}</option>
                        <option value="custom_message">{t('upstreamError.custom')}</option>
                        <option value="moxia_standard">{t('upstreamError.standard')}</option>
                    </select>
                    <Input
                        value={upstreamErrorCustomMessage}
                        onChange={(event) => setUpstreamErrorCustomMessage(event.target.value)}
                        onBlur={() => handleSave(SettingKey.UpstreamErrorCustomMessage, upstreamErrorCustomMessage, initialUpstreamErrorCustomMessage.current)}
                        placeholder={t('upstreamError.customPlaceholder')}
                        disabled={upstreamErrorBodyMode !== 'custom_message'}
                        className="rounded-xl"
                    />
                </div>
            </div>
        </SystemCard>
    );
    return { checkInCard, upstreamErrorCard };
}
