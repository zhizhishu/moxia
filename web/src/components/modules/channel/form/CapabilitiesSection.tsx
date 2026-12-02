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
        <>
            {toggleVisibility.context1m && (
                <div className="rounded-xl border border-border bg-background/70 p-3">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="min-w-0 space-y-1">
                            <div className="text-xs font-semibold text-card-foreground">{t('context1m')}<HelpTip text={t('context1mTip')} label={t('context1m')} /></div>
                            <p className="text-xs leading-relaxed text-muted-foreground">{t('context1mHint')}</p>
                        </div>
                        <label className="inline-flex shrink-0 items-center gap-2 rounded-lg border border-border bg-muted/30 px-2.5 py-1.5 text-xs text-muted-foreground">
                            <Switch
                                checked={formData.anthropic_context_1m}
                                onCheckedChange={(checked) => onFormDataChange({ ...formData, anthropic_context_1m: checked })}
                                aria-label={t('context1m')}
                            />
                            <span>{formData.anthropic_context_1m ? t('switchOn') : t('switchOff')}</span>
                        </label>
                    </div>
                </div>
            )}
            {toggleVisibility.thinkingToContent && (
                <div className="rounded-xl border border-border bg-background/70 p-3">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="min-w-0 space-y-1">
                            <div className="text-xs font-semibold text-card-foreground">{t('thinkingToContent')}<HelpTip text={t('thinkingToContentTip')} label={t('thinkingToContent')} /></div>
                            <p className="text-xs leading-relaxed text-muted-foreground">{t('thinkingToContentHint')}</p>
                        </div>
                        <label className="inline-flex shrink-0 items-center gap-2 rounded-lg border border-border bg-muted/30 px-2.5 py-1.5 text-xs text-muted-foreground">
                            <Switch
                                checked={formData.thinking_to_content}
                                onCheckedChange={(checked) => onFormDataChange({ ...formData, thinking_to_content: checked })}
                                aria-label={t('thinkingToContent')}
                            />
                            <span>{formData.thinking_to_content ? t('switchOn') : t('switchOff')}</span>
                        </label>
                    </div>
                </div>
            )}
            {toggleVisibility.embeddings && (
                <div className="rounded-xl border border-border bg-background/70 p-3">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="min-w-0 space-y-1">
                            <div className="text-xs font-semibold text-card-foreground">{t('embeddingsCapability')}<HelpTip text={t('embeddingsCapabilityTip')} label={t('embeddingsCapability')} /></div>
                            <p className="text-xs leading-relaxed text-muted-foreground">{t('embeddingsCapabilityHint')}</p>
                            {toggleVisibility.embeddingsAnthropicNote && (
                                <p className="text-xs leading-relaxed text-amber-700 dark:text-amber-400">{t('embeddingsCapabilityAnthropicNote')}</p>
                            )}
                        </div>
                        <label className="inline-flex shrink-0 items-center gap-2 rounded-lg border border-border bg-muted/30 px-2.5 py-1.5 text-xs text-muted-foreground">
                            <Switch
                                checked={embeddingsCapabilityEnabled}
                                onCheckedChange={(checked) => onFormDataChange({ ...formData, capabilities: setChannelCapability(formData.capabilities, CAPABILITY_EMBEDDINGS, checked) })}
                                aria-label={t('embeddingsCapability')}
                            />
                            <span>{embeddingsCapabilityEnabled ? t('embeddingsCapabilityOn') : t('embeddingsCapabilityOff')}</span>
                        </label>
                    </div>
                    {embeddingsCapabilityEnabled && <div className="mt-3 space-y-2">{embeddingsPathField}</div>}
                </div>
            )}
            {toggleVisibility.embeddingsPathOnly && (
                <div className="rounded-xl border border-border bg-background/70 p-3 space-y-2">{embeddingsPathField}</div>
            )}
        </>
    );
    return { capabilitiesBlock, hasCapabilityItems };
}
