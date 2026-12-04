'use client';

import { useTranslations } from 'next-intl';
import { useSettingList, useSetSetting } from '@/api/endpoints/setting';
import { useSystemState } from './system/useSystemState';
import { createSystemActions } from './system/useSystemActions';
import { useSystemSettingsSync, type SettingSystemSection } from './system/settings';
import { useNetworkSection } from './system/NetworkSection';
import { useHeaderProfile } from './system/HeaderProfile';
import { renderHeaderDialog } from './system/HeaderDialog';
import { renderFingerprintSections } from './system/FingerprintSections';
import { renderCacheSections } from './system/CacheSections';
import { renderStreamSection } from './system/StreamSection';
import { renderRegistrationSection } from './system/RegistrationSection';
import { renderUserSections } from './system/UserSections';
import { renderCompatSection } from './system/CompatSection';

export type { SettingSystemSection } from './system/settings';
export { normalizeDefaultEffort } from './system/settings';

export function SettingSystem({ section, className = '' }: { section?: SettingSystemSection; className?: string } = {}) {
    const t = useTranslations('setting');
    const { data: settings } = useSettingList();
    // One observer and pending gate for all sections, even in the all-cards view.
    const setSetting = useSetSetting();
    const state = useSystemState();
    useSystemSettingsSync(settings, state);
    const context = { ...state, ...createSystemActions(state, setSetting, t), t, setSetting, className };
    // Render helpers preserve the existing shallow tree; all hooks remain unconditional.
    const { networkCard, statsCard } = useNetworkSection(context);
    const headers = useHeaderProfile(context);
    const dialogNode = renderHeaderDialog(context, headers);
    const { claudeCard, codexCard } = renderFingerprintSections(context, headers);
    const { cacheCard, betaStripCard } = renderCacheSections(context);
    const streamCard = renderStreamSection(context);
    const registrationCard = renderRegistrationSection(context);
    const { checkInCard, upstreamErrorCard } = renderUserSections(context);
    const { compatCard } = renderCompatSection(context);

    switch (section) {
        case 'network': return networkCard;
        case 'stats': return statsCard;
        case 'claude': return <>{claudeCard}{dialogNode}</>;
        case 'codex': return <>{codexCard}{dialogNode}</>;
        case 'claudeBetaStrip': return betaStripCard;
        case 'cache': return cacheCard;
        case 'stream': return streamCard;
        case 'registration': return registrationCard;
        case 'checkIn': return checkInCard;
        case 'upstreamError': return upstreamErrorCard;
        case 'compat': return compatCard;
        default:
            return (
                <>
                    {networkCard}
                    {statsCard}
                    {claudeCard}
                    {codexCard}
                    {cacheCard}
                    {betaStripCard}
                    {dialogNode}
                    {streamCard}
                    {registrationCard}
                    {checkInCard}
                    {upstreamErrorCard}
                    {compatCard}
                </>
            );
    }
}
