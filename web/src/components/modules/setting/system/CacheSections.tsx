import { AlertTriangle, Coins, HelpCircle } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { SettingKey } from '@/api/endpoints/setting';
import { SettingText, SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

export function renderCacheSections(context: SystemContext) {
    const { t, className, openAIAutoPromptCacheKey, handleOpenAIAutoPromptCacheKeyChange,
        anthropicAutoCacheControl, handleAnthropicAutoCacheControlChange,
        claudeBetaStripFlags, setClaudeBetaStripFlags, initialClaudeBetaStripFlags, handleSave } = context;
    const cacheCard = (
        <SystemCard key="cache" icon={Coins} title={t('sections.cache')} className={className}>
            <div className="grid min-w-0 gap-3">
                <p className="text-xs leading-5 text-muted-foreground">{t('cacheCard.description')}</p>
                <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                    <div className="flex items-start justify-between gap-3 rounded-2xl bg-surface-region p-3" data-slot="region">
                        <SettingText
                            strong
                            label={t('openAIAutoPromptCacheKey.label')}
                            description={t('openAIAutoPromptCacheKey.description')}
                            hint={t('openAIAutoPromptCacheKey.hint')}
                        />
                        <Switch
                            checked={openAIAutoPromptCacheKey}
                            onCheckedChange={handleOpenAIAutoPromptCacheKeyChange}
                            aria-label={t('openAIAutoPromptCacheKey.label')}
                            className="shrink-0"
                        />
                    </div>
                    <div className="flex items-start justify-between gap-3 rounded-2xl bg-surface-region p-3" data-slot="region">
                        <SettingText
                            strong
                            label={t('anthropicAutoCacheControl.label')}
                            description={t('anthropicAutoCacheControl.description')}
                            hint={t('anthropicAutoCacheControl.hint')}
                        />
                        <Switch
                            checked={anthropicAutoCacheControl}
                            onCheckedChange={handleAnthropicAutoCacheControlChange}
                            aria-label={t('anthropicAutoCacheControl.label')}
                            className="shrink-0"
                        />
                    </div>
                </div>
            </div>
        </SystemCard>
    );
    const betaStripCard = (
        <div className={`flex min-w-0 flex-col gap-3 rounded-3xl border border-border bg-card p-4 sm:flex-row sm:items-start sm:justify-between sm:p-6 ${className}`}>
            <div className="flex min-w-0 items-start gap-3">
                <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium">{t('claudeBetaStripFlags.label')}</span>
                        <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">
                            {t('claudeBetaStripFlags.defaultHint')}
                        </span>
                        <TooltipProvider>
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                </TooltipTrigger>
                                <TooltipContent className="max-w-xs">
                                    {t('claudeBetaStripFlags.hint')}
                                </TooltipContent>
                            </Tooltip>
                        </TooltipProvider>
                    </div>
                    <p className="text-xs leading-5 text-muted-foreground">
                        {t('claudeBetaStripFlags.description')}
                    </p>
                </div>
            </div>
            <Input
                value={claudeBetaStripFlags}
                onChange={(event) => setClaudeBetaStripFlags(event.target.value)}
                onBlur={() => handleSave(
                    SettingKey.ClaudeBetaStripFlags,
                    claudeBetaStripFlags,
                    initialClaudeBetaStripFlags.current
                )}
                placeholder={t('claudeBetaStripFlags.placeholder')}
                aria-label={t('claudeBetaStripFlags.label')}
                className="w-full min-w-0 rounded-xl font-mono text-xs sm:w-80"
            />
        </div>
    );
    return { cacheCard, betaStripCard };
}
