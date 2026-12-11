import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { CAPABILITY_EMBEDDINGS, channelToggleVisibility, hasChannelCapability, setChannelCapability } from '@/lib/channel-capabilities';
import { HelpTip } from './SectionPrimitives';
import type { FormContext } from './types';

export function renderCapabilitiesSection({ formData, onFormDataChange, t, idPrefix }: FormContext) {
    const embeddingsCapabilityEnabled = hasChannelCapability(formData.capabilities, CAPABILITY_EMBEDDINGS);
    const toggleVisibility = channelToggleVisibility(formData.type);
    const hasCapabilityItems = toggleVisibility.context1m || toggleVisibility.thinkingToContent
        || toggleVisibility.embeddings || toggleVisibility.embeddingsPathOnly;
    const embeddingsPathField = (
        <>
            <label htmlFor={`${idPrefix}-openai-embeddings-path`} className="text-sm font-medium text-card-foreground">
                {t('embeddingsPath')}
            </label>
            <Input
                id={`${idPrefix}-openai-embeddings-path`}
                type="text"
                value={formData.openai_embeddings_path}
                onChange={(e) => onFormDataChange({ ...formData, openai_embeddings_path: e.target.value })}
                placeholder="/v1/embeddings"
                className="rounded-xl"
            />
            <p className="text-xs leading-relaxed text-muted-foreground">{t('embeddingsPathHint')}</p>
        </>
    );
    const capabilitiesBlock = (
        <div className="grid grid-cols-1 gap-x-6 gap-y-4 sm:grid-cols-2">
            {toggleVisibility.context1m && (
                <div className="flex min-w-0 items-start gap-3">
                    <Switch
                        id={`${idPrefix}-context-1m`}
                        checked={formData.anthropic_context_1m}
                        onCheckedChange={(checked) => onFormDataChange({ ...formData, anthropic_context_1m: checked })}
                        aria-label={t('context1m')}
                    />
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1 text-sm font-medium text-card-foreground">
                            <label htmlFor={`${idPrefix}-context-1m`}>{t('context1m')}</label>
                            <HelpTip text={t('context1mTip')} label={t('context1m')} />
                        </div>
                    </div>
                </div>
            )}
            {toggleVisibility.thinkingToContent && (
                <div className="flex min-w-0 items-start gap-3">
                    <Switch
                        id={`${idPrefix}-thinking-to-content`}
                        checked={formData.thinking_to_content}
                        onCheckedChange={(checked) => onFormDataChange({ ...formData, thinking_to_content: checked })}
                        aria-label={t('thinkingToContent')}
                    />
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1 text-sm font-medium text-card-foreground">
                            <label htmlFor={`${idPrefix}-thinking-to-content`}>{t('thinkingToContent')}</label>
                            <HelpTip text={t('thinkingToContentTip')} label={t('thinkingToContent')} />
                        </div>
                    </div>
                </div>
            )}
            {toggleVisibility.embeddings && (
                <div className="flex min-w-0 items-start gap-3">
                    <Switch
                        id={`${idPrefix}-embeddings-capability`}
                        checked={embeddingsCapabilityEnabled}
                        onCheckedChange={(checked) => onFormDataChange({ ...formData, capabilities: setChannelCapability(formData.capabilities, CAPABILITY_EMBEDDINGS, checked) })}
                        aria-label={t('embeddingsCapability')}
                    />
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1 text-sm font-medium text-card-foreground">
                            <label htmlFor={`${idPrefix}-embeddings-capability`}>{t('embeddingsCapability')}</label>
                            <HelpTip text={t('embeddingsCapabilityTip')} label={t('embeddingsCapability')} />
                        </div>
                        {toggleVisibility.embeddingsAnthropicNote && (
                            <p className="text-xs leading-relaxed text-amber-700 dark:text-amber-400">{t('embeddingsCapabilityAnthropicNote')}</p>
                        )}
                    </div>
                </div>
            )}
            {toggleVisibility.embeddings && embeddingsCapabilityEnabled && (
                <div className="grid min-w-0 grid-rows-[1fr] animate-[reveal-rows_280ms_var(--motion-enter-ease)] motion-reduce:animate-none sm:col-span-2">
                    <div className="min-h-0 min-w-0 overflow-hidden -m-1 p-1">
                        <div className="space-y-2">{embeddingsPathField}</div>
                    </div>
                </div>
            )}
            {toggleVisibility.embeddingsPathOnly && (
                <div className="min-w-0 space-y-2 sm:col-span-2">{embeddingsPathField}</div>
            )}
        </div>
    );
    return { capabilitiesBlock, hasCapabilityItems };
}
