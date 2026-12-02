import { useEffect, useRef } from 'react';
import { ChannelType } from '@/api/endpoints/channel';
import { useFingerprintProfileList } from '@/api/endpoints/fingerprint-profile';
import { Fingerprint } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { isChatShapeChannel } from './helpers';
import type { FormContext } from './types';

export function useIdentitySection({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const { data: fingerprintProfiles } = useFingerprintProfileList();
    const sortedFingerprintProfiles = [...(fingerprintProfiles ?? [])].sort((a, b) => a.id - b.id);
    const fallbackProfileId = sortedFingerprintProfiles[0]?.id ?? 0;
    const currentProfileId = formData.cloak_profile_id ?? 0;
    const resolvedProfileId = sortedFingerprintProfiles.some((p) => p.id === currentProfileId) ? currentProfileId : fallbackProfileId;
    // Once per mount, after profiles load. Never overwrite a valid in-progress choice.
    const appliedProfileFallback = useRef(false);
    useEffect(() => {
        if (appliedProfileFallback.current) return;
        if (sortedFingerprintProfiles.length === 0) return;
        appliedProfileFallback.current = true;
        const stored = formData.cloak_profile_id ?? 0;
        const valid = sortedFingerprintProfiles.some((p) => p.id === stored);
        if (!valid && fallbackProfileId > 0) {
            onFormDataChange({ ...formData, cloak_profile_id: fallbackProfileId });
        }
    }, [sortedFingerprintProfiles, fallbackProfileId, formData, onFormDataChange]);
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
                            <label className="flex h-10 w-full cursor-pointer items-center gap-2.5 rounded-xl border border-border bg-background px-4 text-sm text-foreground">
                                <Switch
                                    id={`${idPrefix}-cloak-mode`}
                                    checked={(formData.cloak_mode || 'auto') !== 'never'}
                                    onCheckedChange={(checked) => onFormDataChange({ ...formData, cloak_mode: checked ? 'auto' : 'never' })}
                                    aria-label={t('cloakModeField')}
                                />
                                <span>{(formData.cloak_mode || 'auto') !== 'never' ? t('cloakModeOn') : t('cloakModeOff')}</span>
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
                        value={String(resolvedProfileId)}
                        onValueChange={(value) => onFormDataChange({ ...formData, cloak_profile_id: Number(value) })}
                    >
                        <SelectTrigger id={`${idPrefix}-cloak-profile`} className="rounded-xl w-full border border-border px-4 py-2 text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-xl">
                            {sortedFingerprintProfiles.map((profile) => (
                                <SelectItem key={profile.id} className="rounded-xl" value={String(profile.id)}>{profile.name}</SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </div>
                <p className="text-xs leading-relaxed text-muted-foreground">{t('cloakProfileHint')}</p>
            </div>
        </>
    );
}
