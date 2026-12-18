import { useEffect, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useIsMobile } from '@/hooks/useIsMobile';
import { channelCapabilityOnCount } from '@/lib/channel-capabilities';
import { useNavStore } from '../navbar/nav-store';
import { X } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { IntentActions, INTENT_ROW } from '../../ui/intent-actions';
import { ModelAuditChipDot, ModelAuditChipExpand, ModelAuditChipToolbar, filterAuditChips, useModelAuditChips } from './audit/ModelChipDots';
import { useModelChipCollapse, type ModelToolbarProps, type EnabledModelsProps } from './form/ModelAudit';
import { MobileSection } from './form/SectionPrimitives';
import { DesktopSectionNav, DesktopSectionPanel, revealInvalidField, type DesktopSection } from './form/DesktopSectionNav';
import { renderActions, renderBasicSections } from './form/BasicSections';
import { useSchedulingSections } from './form/SchedulingSections';
import { useAccessPlansField } from './form/AccessPlansField';
import { useKeysSection } from './form/KeysSection';
import { useModelSelection } from './form/useModelSelection';
import { useModelMappingCatalog } from './form/useModelMappingCatalog';
import { useChannelTest } from './form/useChannelTest';
import { renderModelsSection } from './form/ModelsSection';
import { renderCapabilitiesSection } from './form/CapabilitiesSection';
import { useIdentitySection } from './form/IdentitySection';
import { useProxySection } from './form/ProxySection';
import { renderReliabilitySections } from './form/ReliabilitySections';
import { useHeadersSection } from './form/HeadersSection';
import { renderRewriteSections } from './form/RewriteSections';
import type { ChannelFormProps } from './form/types';

export type { ChannelKeyFormItem, ChannelFormData, ChannelFormProps } from './form/types';
export type { ParamOverrideState } from './form/helpers';
export { normalizeBaseUrlForChannelType, inspectParamOverride, tidyParamOverride } from './form/helpers';

export function ChannelForm({
    formData,
    onFormDataChange,
    onSubmit,
    isPending,
    submitText,
    pendingText,
    onCancel,
    cancelText,
    idPrefix = 'channel',
    channelId,
    formId,
    hideMobileActions = false,
}: ChannelFormProps) {
    const t = useTranslations('channel.form');
    const isMobile = useIsMobile();
    const [section, setSection] = useState<DesktopSection>('basic');
    // Preserve the original one-row-at-a-time initialization and early returns.
    useEffect(() => {
        if (!formData.base_urls || formData.base_urls.length === 0) {
            onFormDataChange({ ...formData, base_urls: [{ url: '', delay: 0 }] });
            return;
        }
        if (!formData.keys || formData.keys.length === 0) {
            onFormDataChange({ ...formData, keys: [{ enabled: true, channel_key: '' }] });
            return;
        }
    }, [formData, onFormDataChange]);

    const context = { formData, onFormDataChange, channelId, t, idPrefix, isMobile };
    // All stateful sections run unconditionally, including hidden advanced/mobile fields.
    const models = useModelSelection(context);
    const keysBlock = useKeysSection(context);
    const proxyBlock = useProxySection(context);
    const { gateCard, raceField } = useSchedulingSections(context);
    const { accessPlansField, plans, plansLoaded } = useAccessPlansField(context);
    const mappingCatalog = useModelMappingCatalog(context, plans, plansLoaded, models);
    const cloakBlock = useIdentitySection(context);
    const testing = useChannelTest(context, models);
    const headersBlock = useHeadersSection(context);
    const { nameField, typeField, keyStrategyField, baseUrlsBlock, enabledRow } = renderBasicSections(context, testing.channelTest.isPending);
    const { modelsCore, testResultBlock } = renderModelsSection(context, models, testing, { EnabledModelsToolbar, EnabledModelsWithAudit }, mappingCatalog);
    const { capabilitiesBlock, hasCapabilityItems } = renderCapabilitiesSection(context);
    const { breakerBlock, probeBlock } = renderReliabilitySections(context);
    const { pathsBlock, regexBlock, paramBlock } = renderRewriteSections(context);
    const setActiveNavItem = useNavStore((state) => state.setActiveItem);
    // 去向说明不再拆「一句提示 + 一个链接」：单一短链接就是唯一入口（label 复用 promptMovedHint）。
    const promptBlock = (
        <p className="text-xs leading-5">
            <button
                type="button"
                onClick={() => setActiveNavItem('prompt')}
                className="rounded text-muted-foreground underline decoration-dotted underline-offset-2 transition-colors hover:text-foreground"
            >
                {t('promptMovedHint')}
            </button>
        </p>
    );
    const actionsBlock = renderActions({ formData, onFormDataChange, onSubmit, isPending, submitText, pendingText, onCancel, cancelText }, isMobile);
    if (!isMobile) {
        const panel = { active: section, idPrefix };
        return (
            <form noValidate onSubmit={(event) => {
                if (revealInvalidField(event.currentTarget, setSection)) { event.preventDefault(); return; }
                onSubmit(event);
            }} className="space-y-6 px-1">
                <DesktopSectionNav {...panel} onChange={setSection} t={t} formData={formData} />
                <DesktopSectionPanel {...panel} section="basic">
                    <div className="grid min-w-0 grid-cols-12 items-start gap-4">
                        <div className="col-span-5 min-w-0">{nameField}</div>
                        <div className="col-span-3 min-w-0">{typeField}</div>
                        <div className="col-span-4 min-w-0">{accessPlansField}</div>
                    </div>
                    {baseUrlsBlock}
                    {keysBlock}
                    {modelsCore}
                    {hasCapabilityItems && capabilitiesBlock}
                    {testResultBlock}
                    {enabledRow}
                </DesktopSectionPanel>
                <DesktopSectionPanel {...panel} section="limits">
                    <div className="grid grid-cols-2 items-start gap-6 [&>*]:min-w-0">
                        {keyStrategyField}
                        {raceField}
                    </div>
                    {gateCard}
                </DesktopSectionPanel>
                <DesktopSectionPanel {...panel} section="protect">
                    <div className="grid grid-cols-2 items-start gap-8">
                        {breakerBlock}
                        {probeBlock}
                    </div>
                </DesktopSectionPanel>
                <DesktopSectionPanel {...panel} section="advanced">
                    <div className="grid grid-cols-2 items-start gap-8">
                        <div className="min-w-0 space-y-6">
                            {proxyBlock}
                            {cloakBlock}
                            {regexBlock}
                            {pathsBlock}
                        </div>
                        <div className="min-w-0 space-y-6">
                            {headersBlock}
                            {paramBlock}
                            {promptBlock}
                        </div>
                    </div>
                </DesktopSectionPanel>
                {actionsBlock}
            </form>
        );
    }

    const capabilityOnCount = channelCapabilityOnCount(formData);
    const rewriteOnCount = [formData.match_regex.trim(), formData.param_override.trim()].filter(Boolean).length;
    const headerCount = (formData.custom_header ?? []).filter((h) => h.header_key.trim()).length;
    const strategyLabel = (formData.key_select_strategy ?? 0) === 1 ? t('keySelectStrategySticky') : t('keySelectStrategyCostBalanced');
    return (
        <form id={formId} onSubmit={onSubmit} className="space-y-4 px-1">
            <div className="grid grid-cols-1 gap-4">
                {nameField}
                {typeField}
            </div>
            {accessPlansField}
            {baseUrlsBlock}
            {keysBlock}
            <div className="space-y-4">
                {modelsCore}
                {testResultBlock}
            </div>
            {enabledRow}
            <MobileSection title={t('mobileSection.scheduling')} summary={strategyLabel}>
                <div className="grid grid-cols-1 gap-4">
                    {gateCard}
                    {raceField}
                    {keyStrategyField}
                </div>
                {breakerBlock}
                {probeBlock}
            </MobileSection>
            {hasCapabilityItems && (
                <MobileSection title={t('mobileSection.capabilities')} summary={capabilityOnCount > 0 ? t('mobileSection.summaryOn', { count: capabilityOnCount }) : t('mobileSection.summaryNone')}>
                    {capabilitiesBlock}
                </MobileSection>
            )}
            <MobileSection title={t('mobileSection.proxy')} summary={formData.proxy ? t('switchOn') : t('switchOff')}>
                {proxyBlock}
            </MobileSection>
            <MobileSection title={t('mobileSection.identity')} summary={!['never', 'off', 'false', 'disabled'].includes((formData.cloak_mode || 'auto').trim().toLowerCase()) ? t('cloakModeOn') : t('cloakModeOff')}>
                {cloakBlock}
            </MobileSection>
            <MobileSection title={t('mobileSection.pathsHeaders')} summary={headerCount > 0 ? t('mobileSection.summaryHeaders', { count: headerCount }) : t('mobileSection.summaryNone')}>
                {pathsBlock}
                {headersBlock}
            </MobileSection>
            <MobileSection title={t('mobileSection.rewrite')} summary={rewriteOnCount > 0 ? t('mobileSection.summaryOn', { count: rewriteOnCount }) : t('mobileSection.summaryNone')}>
                {regexBlock}
                {paramBlock}
                {promptBlock}
            </MobileSection>
            {!hideMobileActions && (
                <div className="sticky bottom-0 z-10 -mx-1 border-t border-border/50 bg-card px-1 pb-1">
                    {actionsBlock}
                </div>
            )}
        </form>
    );
}

// Keep the original audit import boundary for existing shallow consumers.
function EnabledModelsToolbar({ channelId, models, query, setQuery, filter, setFilter }: ModelToolbarProps) {
    const items = useModelAuditChips(channelId, models);
    if (!channelId) return null;
    return <ModelAuditChipToolbar items={items} query={query} setQuery={setQuery} filter={filter} setFilter={setFilter} />;
}

function EnabledModelsWithAudit(props: EnabledModelsProps) {
    const { channelId, models, query, filter, expanded, onToggleExpand, onRemove } = props;
    const items = useModelAuditChips(channelId, models);
    const shown = filterAuditChips(items, query, filter);
    const { wrapRef, needsExpand } = useModelChipCollapse(props, shown);
    return (
        <>
            <div ref={wrapRef} className="flex min-w-0 flex-wrap gap-1.5">
                {shown.map((item) => (
                    <Badge key={item.model} variant="secondary" className={`max-w-full bg-muted hover:bg-muted/80 ${INTENT_ROW}`}>
                        {channelId ? (
                            <ModelAuditChipDot channelId={channelId} model={item.model}>
                                <span className="min-w-0 truncate" title={item.model}>{item.model}</span>
                            </ModelAuditChipDot>
                        ) : (
                            <span className="min-w-0 truncate" title={item.model}>{item.model}</span>
                        )}
                        <IntentActions>
                            <button
                                type="button"
                                data-compact="true"
                                onClick={() => onRemove(item.model)}
                                className="ml-1 min-h-0 min-w-0 shrink-0 rounded-sm opacity-70 hover:opacity-100 focus:outline-none focus:ring-1 focus:ring-ring"
                            >
                                <X className="h-3 w-3" />
                            </button>
                        </IntentActions>
                    </Badge>
                ))}
            </div>
            <ModelAuditChipExpand total={shown.length} needsExpand={needsExpand} expanded={expanded} onToggle={onToggleExpand} />
        </>
    );
}
