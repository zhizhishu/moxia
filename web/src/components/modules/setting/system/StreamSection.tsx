import { Clock, Fingerprint, HelpCircle, Radio } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

export function renderStreamSection(context: SystemContext) {
    const { t, className, streamKeepaliveInterval, setStreamKeepaliveInterval, handleStreamKeepaliveIntervalBlur,
        firstByteKeepaliveDelay, setFirstByteKeepaliveDelay, handleFirstByteKeepaliveDelayBlur,
        streamDataTimeoutInterval, setStreamDataTimeoutInterval, handleStreamDataTimeoutIntervalBlur,
        firstTokenTimeOutDefault, setFirstTokenTimeOutDefault, handleFirstTokenTimeOutDefaultBlur,
        firstTokenTimeoutSwitchChannel, handleFirstTokenTimeoutSwitchChannelChange,
        upstreamHeaderTimeout, setUpstreamHeaderTimeout, handleUpstreamHeaderTimeoutBlur,
        responsesSessionTTL, setResponsesSessionTTL, handleResponsesSessionTTLBlur } = context;
    return (
        <SystemCard key="stream" icon={Radio} title={t('sections.stream')} className={className}>
            <div className="grid gap-3 rounded-2xl border border-border/70 bg-muted/20 p-3">
                <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Radio className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('streamKeepalive.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">
                                    {t('streamKeepalive.disabledHint')}
                                </span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild>
                                            <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                        </TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('streamKeepalive.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('streamKeepalive.description')}</p>
                            <p className="break-all text-[11px] leading-5 text-muted-foreground">
                                <span className="font-mono">OCTOPUS_RELAY_STREAM_KEEPALIVE_INTERVAL_SECONDS</span>
                                {' '}
                                {t('streamKeepalive.envHint')}
                            </p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            step="1"
                            inputMode="numeric"
                            value={streamKeepaliveInterval}
                            onChange={(event) => setStreamKeepaliveInterval(event.target.value)}
                            onBlur={handleStreamKeepaliveIntervalBlur}
                            placeholder={t('streamKeepalive.placeholder')}
                            aria-label={t('streamKeepalive.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('streamKeepalive.seconds')}</span>
                    </div>
                </div>
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Radio className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('firstByteKeepalive.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">{t('firstByteKeepalive.disabledHint')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('firstByteKeepalive.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('firstByteKeepalive.description')}</p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            step="1"
                            inputMode="numeric"
                            value={firstByteKeepaliveDelay}
                            onChange={(event) => setFirstByteKeepaliveDelay(event.target.value)}
                            onBlur={handleFirstByteKeepaliveDelayBlur}
                            placeholder={t('firstByteKeepalive.placeholder')}
                            aria-label={t('firstByteKeepalive.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('firstByteKeepalive.seconds')}</span>
                    </div>
                </div>
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Radio className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('streamDataTimeout.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">{t('streamDataTimeout.disabledHint')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('streamDataTimeout.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('streamDataTimeout.description')}</p>
                            <p className="break-all text-[11px] leading-5 text-muted-foreground">
                                <span className="font-mono">OCTOPUS_RELAY_STREAM_DATA_INTERVAL_TIMEOUT_SECONDS</span>
                                {' '}
                                {t('streamDataTimeout.envHint')}
                            </p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            step="1"
                            inputMode="numeric"
                            value={streamDataTimeoutInterval}
                            onChange={(event) => setStreamDataTimeoutInterval(event.target.value)}
                            onBlur={handleStreamDataTimeoutIntervalBlur}
                            placeholder={t('streamDataTimeout.placeholder')}
                            aria-label={t('streamDataTimeout.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('streamDataTimeout.seconds')}</span>
                    </div>
                </div>
                {/* 首字超时（未提交首字）：deadline 与超出后的取扱放在同一行。 */}
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Clock className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('firstTokenTimeOutDefault.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">{t('firstTokenTimeOutDefault.defaultHint')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('firstTokenTimeOutDefault.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('firstTokenTimeOutDefault.description')}</p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            step="1"
                            inputMode="numeric"
                            value={firstTokenTimeOutDefault}
                            onChange={(event) => setFirstTokenTimeOutDefault(event.target.value)}
                            onBlur={handleFirstTokenTimeOutDefaultBlur}
                            placeholder={t('firstTokenTimeOutDefault.placeholder')}
                            aria-label={t('firstTokenTimeOutDefault.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('firstTokenTimeOutDefault.seconds')}</span>
                    </div>
                </div>
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-center sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Radio className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('firstTokenTimeoutSwitch.label')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs whitespace-pre-line">{t('firstTokenTimeoutSwitch.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('firstTokenTimeoutSwitch.description')}</p>
                        </div>
                    </div>
                    <div className="flex items-center gap-2 self-start sm:shrink-0 sm:self-center">
                        <span className="text-xs text-muted-foreground">
                            {firstTokenTimeoutSwitchChannel ? t('firstTokenTimeoutSwitch.stateOn') : t('firstTokenTimeoutSwitch.stateOff')}
                        </span>
                        <Switch
                            checked={firstTokenTimeoutSwitchChannel}
                            onCheckedChange={handleFirstTokenTimeoutSwitchChannelChange}
                            aria-label={t('firstTokenTimeoutSwitch.label')}
                            className="shrink-0"
                        />
                    </div>
                </div>
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Clock className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('upstreamHeaderTimeout.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">{t('upstreamHeaderTimeout.disabledHint')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('upstreamHeaderTimeout.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('upstreamHeaderTimeout.description')}</p>
                            <p className="break-all text-[11px] leading-5 text-muted-foreground">
                                <span className="font-mono">OCTOPUS_UPSTREAM_HEADER_TIMEOUT_SECONDS</span>
                                {' '}
                                {t('upstreamHeaderTimeout.envHint')}
                            </p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            max="86400"
                            step="1"
                            inputMode="numeric"
                            value={upstreamHeaderTimeout}
                            onChange={(event) => setUpstreamHeaderTimeout(event.target.value)}
                            onBlur={handleUpstreamHeaderTimeoutBlur}
                            placeholder={t('upstreamHeaderTimeout.placeholder')}
                            aria-label={t('upstreamHeaderTimeout.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('upstreamHeaderTimeout.seconds')}</span>
                    </div>
                </div>
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3 sm:flex-row sm:items-start sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <Fingerprint className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                        <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                                <span className="text-sm font-medium">{t('responsesSessionTTL.label')}</span>
                                <span className="rounded-full bg-background px-2 py-0.5 text-[11px] text-muted-foreground">{t('responsesSessionTTL.defaultHint')}</span>
                                <TooltipProvider>
                                    <Tooltip>
                                        <TooltipTrigger asChild><HelpCircle className="size-4 text-muted-foreground cursor-help" /></TooltipTrigger>
                                        <TooltipContent className="max-w-xs">{t('responsesSessionTTL.hint')}</TooltipContent>
                                    </Tooltip>
                                </TooltipProvider>
                            </div>
                            <p className="text-xs leading-5 text-muted-foreground">{t('responsesSessionTTL.description')}</p>
                        </div>
                    </div>
                    <div className="flex w-full min-w-0 items-center gap-2 self-start sm:w-auto sm:shrink-0 sm:self-center">
                        <Input
                            type="number"
                            min="0"
                            step="1"
                            inputMode="numeric"
                            value={responsesSessionTTL}
                            onChange={(event) => setResponsesSessionTTL(event.target.value)}
                            onBlur={handleResponsesSessionTTLBlur}
                            placeholder={t('responsesSessionTTL.placeholder')}
                            aria-label={t('responsesSessionTTL.label')}
                            className="w-24 rounded-xl sm:w-28"
                        />
                        <span className="min-w-0 text-xs text-muted-foreground">{t('responsesSessionTTL.seconds')}</span>
                    </div>
                </div>
            </div>
        </SystemCard>
    );
}
