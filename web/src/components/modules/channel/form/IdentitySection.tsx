import { ChannelType } from '@/api/endpoints/channel';
import { useFingerprintProfileList } from '@/api/endpoints/fingerprint-profile';
import { Fingerprint } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { isChatShapeChannel, normalizeCloakFastMode } from './helpers';
import type { FormContext } from './types';

/** 引用了已经不在列表里的身份档案时的提示：id 留着，界面说清它去哪了。 */
const MISSING_PROFILE_TEXT = '原档案已删除（当前回落全局默认）';

const FAST_OPTIONS = [
    ['', 'cloakFastInherit'],
    ['on', 'cloakFastOn'],
    ['off', 'cloakFastOff'],
] as const;

export function useIdentitySection({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const { data: fingerprintProfiles } = useFingerprintProfileList();
    const sortedFingerprintProfiles = [...(fingerprintProfiles ?? [])].sort((a, b) => a.id - b.id);
    const currentProfileId = formData.cloak_profile_id ?? 0;
    const knownProfile = sortedFingerprintProfiles.find((p) => p.id === currentProfileId);
    // 悬空引用：存了 id，但档案列表里没有它。表单值必须原样保留那个 id（保存时照旧回写），
    // 只在界面上标注它已经没了；绝不把选择悄悄改成「第一个档案」——那是替用户改配置。
    // 列表查成功了但确实是空的（一个档案都没有），同样算“已确认档案不存在”，不能只看 length>0。
    const missingProfile = currentProfileId > 0 && !knownProfile;
    const missingProfileConfirmed = missingProfile && fingerprintProfiles !== undefined;
    const showFastMode = formData.type === ChannelType.OpenAIResponse
        && !['never', 'off', 'false', 'disabled'].includes((formData.cloak_mode || 'auto').trim().toLowerCase());
    const fastMode = showFastMode ? normalizeCloakFastMode(formData.cloak_fast_mode) : '';
    return (
        <>
            <div className="space-y-3 rounded-xl border border-border bg-background/50 p-4">
                {(formData.type === ChannelType.Anthropic || formData.type === ChannelType.OpenAIResponse || isChatShapeChannel(formData.type)) && (
                    <>
                        <div className="flex items-center gap-2">
                            <Fingerprint className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="text-sm font-medium text-card-foreground">
                                {formData.type === ChannelType.Anthropic
                                    ? t('claudeSimulation')
                                    : isChatShapeChannel(formData.type) ? t('cloakMode') : t('codexSimulation')}
                            </span>
                        </div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('cloakModeHint')}</p>
                        <div className="space-y-1.5">
                            <label htmlFor={`${idPrefix}-cloak-mode`} className="text-xs font-medium text-muted-foreground">{t('cloakModeField')}</label>
                            <label className="flex h-10 w-full cursor-pointer items-center gap-2 rounded-xl border border-border bg-background px-4 text-sm text-foreground">
                                <Switch
                                    id={`${idPrefix}-cloak-mode`}
                                    checked={!['never', 'off', 'false', 'disabled'].includes((formData.cloak_mode || 'auto').trim().toLowerCase())}
                                    onCheckedChange={(checked) => onFormDataChange({ ...formData, cloak_mode: checked ? 'auto' : 'never' })}
                                    aria-label={t('cloakModeField')}
                                />
                                <span>{!['never', 'off', 'false', 'disabled'].includes((formData.cloak_mode || 'auto').trim().toLowerCase()) ? t('cloakModeOn') : t('cloakModeOff')}</span>
                            </label>
                        </div>
                        {isChatShapeChannel(formData.type) && (
                            <div className="space-y-1.5">
                                <label htmlFor={`${idPrefix}-cloak-shape`} className="text-xs font-medium text-muted-foreground">{t('cloakShape')}</label>
                                <Select
                                    value={formData.cloak_shape || 'generic'}
                                    onValueChange={(value) => onFormDataChange({ ...formData, cloak_shape: value === 'generic' ? '' : value })}
                                >
                                    <SelectTrigger id={`${idPrefix}-cloak-shape`} className="rounded-xl w-full border border-border px-4 py-2 text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                                        <SelectValue />
                                    </SelectTrigger>
                                    <SelectContent className="rounded-xl">
                                        <SelectItem className="rounded-xl" value="generic">{t('cloakShapeGeneric')}</SelectItem>
                                        <SelectItem className="rounded-xl" value="claude">{t('cloakShapeClaude')}</SelectItem>
                                        <SelectItem className="rounded-xl" value="codex">{t('cloakShapeCodex')}</SelectItem>
                                    </SelectContent>
                                </Select>
                                <p className="text-xs leading-relaxed text-muted-foreground">{t('cloakShapeHint')}</p>
                            </div>
                        )}
                    </>
                )}
                <div className="space-y-1.5">
                    <label htmlFor={`${idPrefix}-cloak-profile`} className="text-xs font-medium text-muted-foreground">{t('cloakProfile')}</label>
                    <Select
                        value={String(currentProfileId)}
                        onValueChange={(value) => onFormDataChange({ ...formData, cloak_profile_id: Number(value) })}
                    >
                        <SelectTrigger id={`${idPrefix}-cloak-profile`} className="rounded-xl w-full border border-border px-4 py-2 text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-xl">
                            <SelectItem className="rounded-xl" value="0">{t('cloakProfileGlobal')}</SelectItem>
                            {missingProfile && (
                                <SelectItem className="rounded-xl" value={String(currentProfileId)}>
                                    {missingProfileConfirmed ? `#${currentProfileId} · ${MISSING_PROFILE_TEXT}` : `#${currentProfileId}`}
                                </SelectItem>
                            )}
                            {sortedFingerprintProfiles.map((profile) => (
                                <SelectItem key={profile.id} className="rounded-xl" value={String(profile.id)}>{profile.name}</SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                    {missingProfileConfirmed && (
                        <p role="status" className="text-xs leading-relaxed text-amber-600 dark:text-amber-400">
                            {`#${currentProfileId} · ${MISSING_PROFILE_TEXT}`}
                        </p>
                    )}
                </div>
                {showFastMode && (
                    <div className="space-y-2">
                        <span className="text-xs font-medium text-muted-foreground">{t('cloakFastMode')}</span>
                        <div role="group" aria-label={t('cloakFastMode')} className="grid grid-cols-3 gap-1 rounded-xl bg-muted p-1">
                            {FAST_OPTIONS.map(([value, label]) => (
                                <button
                                    key={value}
                                    type="button"
                                    aria-pressed={fastMode === value}
                                    className={cn(
                                        'min-h-9 max-md:min-h-11 min-w-0 truncate rounded-lg px-2 py-2 text-xs font-medium transition-colors',
                                        fastMode === value ? 'bg-card font-semibold text-primary shadow-sm' : 'text-muted-foreground',
                                    )}
                                    onClick={() => onFormDataChange({ ...formData, cloak_fast_mode: value })}
                                >
                                    {t(label)}
                                </button>
                            ))}
                        </div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('cloakFastHint')}</p>
                    </div>
                )}
            </div>
        </>
    );
}
