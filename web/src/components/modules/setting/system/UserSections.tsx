import { AlertTriangle, Gift } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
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
                <Select
                    value={checkInRewardMode}
                    onValueChange={(value) => {
                        setCheckInRewardMode(value);
                        handleSave(SettingKey.CheckInRewardMode, value, initialCheckInRewardMode.current);
                    }}
                >
                    <SelectTrigger aria-label={t('checkIn.rewardMode')} className="w-full min-w-0">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                        <SelectItem value="fixed">{t('checkIn.fixed')}</SelectItem>
                        <SelectItem value="random">{t('checkIn.random')}</SelectItem>
                    </SelectContent>
                </Select>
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
                    <Select
                        value={upstreamErrorBodyMode}
                        onValueChange={(next) => {
                            // 仅保存现行错误正文模式。
                            const value = normalizeUpstreamErrorBodyMode(next);
                            setUpstreamErrorBodyMode(value);
                            handleSave(SettingKey.UpstreamErrorBodyMode, value, initialUpstreamErrorBodyMode.current);
                        }}
                    >
                        <SelectTrigger aria-label={t('upstreamError.bodyMode')} className="w-full min-w-0">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                            <SelectItem value="unified">{t('upstreamError.unified')}</SelectItem>
                            <SelectItem value="redacted_upstream">{t('upstreamError.redacted')}</SelectItem>
                            <SelectItem value="custom_message">{t('upstreamError.custom')}</SelectItem>
                            <SelectItem value="moxia_standard">{t('upstreamError.standard')}</SelectItem>
                        </SelectContent>
                    </Select>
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
