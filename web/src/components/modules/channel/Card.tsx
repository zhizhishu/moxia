import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
} from '@/components/ui/morphing-dialog';
import { AlertTriangle, CheckCircle2, Copy, DollarSign, Key, Layers, MessageSquare, Play, XCircle, Server } from 'lucide-react';
import { type StatsMetricsFormatted } from '@/api/endpoints/stats';
import { type Channel, useCopyChannel, useEnableChannel, useResetChannelCircuit, useRunChannelProbe } from '@/api/endpoints/channel';
import { useRequestAuditSetting } from '@/api/endpoints/request-audit';
import { CardContent } from './CardContent';
import { useTranslations } from 'next-intl';
import { Tooltip, TooltipTrigger, TooltipContent } from '@/components/animate-ui/components/animate/tooltip';
import { toast } from '@/components/common/Toast';
import { Switch } from '@/components/ui/switch';
import { useMemo, useState, type MouseEvent } from 'react';
import { cn } from '@/lib/utils';
import { IntentActions, INTENT_ROW } from '../../ui/intent-actions';
import { ChannelAuditSummary } from './audit/ChannelAuditSummary';
import { ChannelTestDialog } from './channel-test-dialog';
import {
    getChannelEndpointFamily,
    getPrimaryChannelModel,
    getSelectedChannelModels,
} from './channel-utils';
import { ChannelPlanBadges } from './ChannelPlanBadges';
import { resolveChannelBoundPlans } from './channel-plan-utils';
import type { AccessPlan } from '@/api/endpoints/access-plan';

export function Card({ channel, stats, layout = 'list', currentRpm = 0, accessPlans }: { channel: Channel; stats: StatsMetricsFormatted; layout?: 'grid' | 'list'; currentRpm?: number; accessPlans?: readonly AccessPlan[] }) {
    const t = useTranslations('channel.card');
    const tMetrics = useTranslations('channel.detail.metrics');
    const enableChannel = useEnableChannel();
    const copyChannel = useCopyChannel();
    const resetCircuit = useResetChannelCircuit();
    const manualProbe = useRunChannelProbe();
    const decisionBase = useRequestAuditSetting().config.channel_id === channel.id;
    const protection = channel.protection?.state;
    const paused = protection === 'resting' || protection === 'risk_stop';
    const stopped = protection === 'tripped' || (!protection && channel.circuit_tripped);
    const [testDialogOpen, setTestDialogOpen] = useState(false);
    const circuitLabel = channel.circuit_remaining_seconds > 0
        ? t('circuit.remaining', { seconds: channel.circuit_remaining_seconds })
        : t('circuit.open');

    const testModels = useMemo(() => getSelectedChannelModels(channel), [channel]);
    const modelCount = testModels.length;
    const firstModel = testModels[0] || '';
    const enabledKeyCount = channel.keys.filter((item) => item.enabled).length;
    const isGridLayout = layout === 'grid';
    const family = getChannelEndpointFamily(channel);
    const primaryModel = getPrimaryChannelModel(channel);
    // 方案徽章：渠道自己的 access_plan_ids 解出展示名；方案列表拉到了才算「能断言没绑」。
    const boundPlans = useMemo(() => resolveChannelBoundPlans(channel, accessPlans), [channel, accessPlans]);
    const plansLoaded = Array.isArray(accessPlans) && accessPlans.length > 0;
    const handleEnableChange = (checked: boolean) => {
        enableChannel.mutate(
            { id: channel.id, enabled: checked, expected_revision: channel.config_revision ?? 0 },
            {
                onSuccess: () => {
                    toast.success(checked ? t('toast.enabled') : t('toast.disabled'));
                },
                onError: (error) => {
                    toast.error(error.message);
                },
            }
        );
    };

    const handleCopyChannel = (event: MouseEvent<HTMLButtonElement>) => {
        event.preventDefault();
        event.stopPropagation();
        copyChannel.mutate(channel, {
            onSuccess: ({ newName }) => {
                toast.success(t('copySuccess', { name: newName }));
            },
            onError: (error) => {
                toast.error(error?.message || t('copyFailed'));
            },
        });
    };

    const probeKey = channel.keys.find((key) => key.enabled && key.id > 0)?.id;
    const modelAlias = channel.probe_model?.trim() || firstModel;
    const probeModel = channel.model_mapping?.[modelAlias]?.trim() || modelAlias;
    const handleProbe = async (event: MouseEvent<HTMLButtonElement>) => {
        event.preventDefault();
        event.stopPropagation();
        if (!probeKey || !probeModel) return;
        try {
            await resetCircuit.mutateAsync({ id: channel.id });
            await manualProbe.mutateAsync({ id: channel.id, key_id: probeKey, model: probeModel });
            toast.success(t('circuit.scheduled'));
        } catch (err) {
            toast.error((err as Error).message);
        }
    };
    const handleResetCircuit = (event: MouseEvent<HTMLButtonElement>) => {
        event.preventDefault();
        event.stopPropagation();
        resetCircuit.mutate(
            { id: channel.id },
            {
                onSuccess: () => toast.success(t('toast.circuitReset')),
                onError: (error) => toast.error(error.message),
            }
        );
    };


    return (
        <MorphingDialog>
            <MorphingDialogTrigger className="h-full w-full">
                <article data-channel-id={channel.id} className={cn(
                    INTENT_ROW,
                    'rounded-lg border border-border bg-card text-card-foreground transition-colors hover:bg-muted/30',
                    isGridLayout
                        ? 'flex h-full min-h-[232px] flex-col gap-3 p-4'
                        : 'grid min-h-[84px] grid-cols-1 items-center gap-3 px-3 py-2 md:grid-cols-[minmax(0,1.4fr)_minmax(0,2fr)_auto] md:px-4'
                )}>
                    <div className="flex min-w-0 items-center gap-3">
                        <span className={cn(
                            'flex h-9 w-9 shrink-0 items-center justify-center rounded-md',
                            channel.enabled ? 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' : 'bg-muted text-muted-foreground'
                        )}>
                            <Server className="size-4" />
                        </span>
                        <div className="min-w-0">
                            <div className={cn('flex min-w-0 items-center gap-2', 'flex-wrap')}>
                                <span className={cn('h-2 w-2 shrink-0 rounded-full', channel.enabled ? 'bg-emerald-500' : 'bg-muted-foreground/50')} />
                                <Tooltip side="top" sideOffset={10} align="center">
                                    <TooltipTrigger asChild>
                                        <h3 className="min-w-0 truncate text-base font-semibold">{channel.name}</h3>
                                    </TooltipTrigger>
                                    <TooltipContent key={channel.name}>{channel.name}</TooltipContent>
                                </Tooltip>
                                {decisionBase && <span className="text-xs font-medium text-primary">⚡ {t('circuit.base')}</span>}
                                {paused && (
                                    <span className={cn('text-xs font-medium', protection === 'resting' ? 'text-amber-700 dark:text-amber-300' : 'text-destructive')}>
                                        {protection === 'resting' ? '🟡 ' + t('circuit.resting') : '🔴 ' + t('circuit.riskStop')}
                                    </span>
                                )}
                                {paused && <button type="button" onClick={handleProbe} onPointerDown={(event) => event.stopPropagation()}
                                    className="min-h-8 min-w-0 rounded-lg px-2 text-xs font-medium text-primary hover:bg-muted disabled:opacity-50 max-md:min-h-11"
                                    disabled={!probeKey || !probeModel || resetCircuit.isPending || manualProbe.isPending}
                                    title={!probeKey || !probeModel ? t('circuit.needProbe') : undefined}>
                                    {t('circuit.probe')}
                                </button>}
                                {stopped && (
                                    <span title={circuitLabel} className="inline-flex shrink-0 items-center gap-1 rounded-md bg-destructive/10 px-1.5 py-0.5 text-xs font-medium text-destructive">
                                        <AlertTriangle aria-hidden className="size-3.5" />
                                        {t('circuit.open')}
                                    </span>
                                )}
                                {/* 列表档：方案徽章贴着渠道名；名字先截断，徽章挤不下就整颗换行。 */}
                                {!isGridLayout && <ChannelPlanBadges plans={boundPlans} plansLoaded={plansLoaded} />}
                            </div>
                            <div className="mt-1 flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                <span>#{channel.id}</span>
                                <span>{family.shortLabel}</span>
                                {primaryModel && <span className={cn('truncate', isGridLayout ? 'max-w-full' : 'max-w-[12rem]')}>{primaryModel}</span>}
                                {/* 网格档：方案徽章排在 #id / 协议 / 主模型之后，窄屏自动换行。 */}
                                {isGridLayout && <ChannelPlanBadges plans={boundPlans} plansLoaded={plansLoaded} />}
                                {/* 近 60 秒实时 RPM：滚动 60 秒窗口，统计所有发往上游的尝试（含失败、重试、探测），
                                    被限流拦下、未发出的请求不计；由外层每 5 秒轮一次，有上限时直接给「n/上限」便于对账。 */}
                                {(channel.rpm_limit > 0 || currentRpm > 0) && (
                                    <Tooltip side="top" sideOffset={10} align="center">
                                        <TooltipTrigger asChild>
                                            <span className={cn(
                                                'shrink-0 rounded-md px-1.5 py-0.5 text-[11px] font-medium tabular-nums',
                                                channel.rpm_limit > 0 && currentRpm >= channel.rpm_limit
                                                    ? 'bg-amber-500/10 text-amber-600 dark:text-amber-400'
                                                    : 'bg-muted text-muted-foreground'
                                            )}>
                                                {channel.rpm_limit > 0
                                                    ? t('currentRpmOfLimit', { n: currentRpm, limit: channel.rpm_limit })
                                                    : t('currentRpm', { n: currentRpm })}
                                            </span>
                                        </TooltipTrigger>
                                        <TooltipContent>{t('currentRpmTip')}</TooltipContent>
                                    </Tooltip>
                                )}
                            </div>
                        </div>
                    </div>

                    <dl className={cn(
                        'grid min-w-0 gap-2 tabular-nums grid-cols-4 [&>*]:col-span-2 [&>*]:min-w-0 max-md:gap-y-3 max-md:[&_dt]:text-xs',
                        // 4/8/12 轨：列表卡手机每行 2、md 可见 3 项（6/8 轨）、lg 6 项各占 2 轨一整行；网格卡固定宽度，始终保持每行 2。
                        !isGridLayout && 'md:grid-cols-8 lg:grid-cols-12'
                    )}>
                        <div className="min-w-0">
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <MessageSquare className="size-3.5 text-primary" />
                                {t('requestCount')}
                            </dt>
                            <dd className="truncate text-sm font-semibold">
                                {stats.request_count.formatted.value}
                                <span className="ml-1 text-xs text-muted-foreground">{stats.request_count.formatted.unit}</span>
                            </dd>
                        </div>
                        <div className="min-w-0">
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <Layers className="size-3.5 text-primary" />
                                {t('models')}
                            </dt>
                            <dd className="text-sm font-semibold">{modelCount}</dd>
                        </div>
                        <div className="min-w-0">
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <Key className="size-3.5 text-primary" />
                                Key
                            </dt>
                            <dd className="text-sm font-semibold">{enabledKeyCount}/{channel.keys.length}</dd>
                        </div>
                        <div className={cn('min-w-0', !isGridLayout && 'hidden lg:block')}>
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <CheckCircle2 className="size-3.5 text-emerald-500" />
                                {tMetrics('successRequests')}
                            </dt>
                            <dd className="text-sm font-semibold">
                                {stats.request_success.formatted.value}
                                <span className="ml-1 text-xs text-muted-foreground">{stats.request_success.formatted.unit}</span>
                            </dd>
                        </div>
                        <div className={cn('min-w-0', !isGridLayout && 'hidden lg:block')}>
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <XCircle className="size-3.5 text-destructive" />
                                {tMetrics('failedRequests')}
                            </dt>
                            <dd className="text-sm font-semibold">
                                {stats.request_failed.formatted.value}
                                <span className="ml-1 text-xs text-muted-foreground">{stats.request_failed.formatted.unit}</span>
                            </dd>
                        </div>
                        <div className={cn('min-w-0', !isGridLayout && 'hidden lg:block')}>
                            <dt className="flex items-center gap-1 text-[11px] text-muted-foreground">
                                <DollarSign className="size-3.5 text-primary" />
                                {t('totalCost')}
                            </dt>
                            <dd className="truncate text-sm font-semibold">
                                {stats.total_cost.formatted.value}
                                <span className="ml-1 text-xs text-muted-foreground">{stats.total_cost.formatted.unit}</span>
                            </dd>
                        </div>
                    </dl>

                    {isGridLayout && (
                        <ChannelAuditSummary
                            channelId={channel.id}
                            models={testModels}
                            className="mt-auto border-t border-border/40 pt-2"
                        />
                    )}

                    <div className={cn(
                        'grid min-w-0 grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2',
                        isGridLayout ? 'pt-3' : 'md:w-56'
                    )}
                        onClick={(event) => event.stopPropagation()}
                        onPointerDown={(event) => event.stopPropagation()}
                    >
                        <Tooltip side="top" sideOffset={10} align="center">
                            <TooltipTrigger asChild>
                                <button
                                    type="button"
                                    className="inline-flex h-8 max-md:h-11 items-center gap-1 overflow-hidden rounded-lg border border-border px-2 text-xs font-medium leading-none text-muted-foreground hover:bg-accent hover:text-accent-foreground disabled:opacity-50"
                                    onClick={(event) => { event.preventDefault(); event.stopPropagation(); setTestDialogOpen(true); }}
                                    disabled={!firstModel}
                                    aria-label={t('testModel')}
                                >
                                    <Play className="size-3.5" />
                                    <span className="min-w-0 truncate">{t('test')}</span>
                                </button>
                            </TooltipTrigger>
                            <TooltipContent>{firstModel ? t('testTooltip', { model: firstModel }) : t('testNeedModel')}</TooltipContent>
                        </Tooltip>
                        <ChannelTestDialog channel={channel} open={testDialogOpen} onOpenChange={setTestDialogOpen} />
                        <IntentActions className="justify-self-center">
                        <Tooltip side="top" sideOffset={10} align="center">
                            <TooltipTrigger asChild>
                                <button
                                    type="button"
                                    className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground hover:bg-accent hover:text-accent-foreground disabled:opacity-50 max-md:size-11"
                                    onClick={handleCopyChannel}
                                    disabled={copyChannel.isPending}
                                    aria-label={t('copy')}
                                >
                                    <Copy className="size-3.5" />
                                </button>
                            </TooltipTrigger>
                            <TooltipContent>{t('copyTooltip')}</TooltipContent>
                        </Tooltip>
                        {stopped && (
                            <Tooltip side="top" sideOffset={10} align="center">
                                <TooltipTrigger asChild>
                                    <button
                                        type="button"
                                        className="inline-flex h-8 items-center whitespace-nowrap rounded-lg border border-border px-2 text-xs font-medium hover:bg-muted disabled:opacity-50 max-md:h-11"
                                        onClick={handleResetCircuit}
                                        disabled={resetCircuit.isPending}
                                        aria-label={t('circuit.reset')}
                                    >
                                        {t('circuit.reset')}
                                    </button>
                                </TooltipTrigger>
                                <TooltipContent>{circuitLabel} · {t('circuit.tooltip', { count: channel.circuit_open_keys })}</TooltipContent>
                            </Tooltip>
                        )}
                        </IntentActions>
                        <Tooltip side="top" sideOffset={10} align="center">
                            <TooltipTrigger asChild>
                                <div className="inline-flex shrink-0 items-center">
                                    <Switch
                                        checked={channel.enabled}
                                        onCheckedChange={handleEnableChange}
                                        disabled={enableChannel.isPending}
                                        aria-label={t('enableSwitch')}
                                    />
                                </div>
                            </TooltipTrigger>
                            <TooltipContent>{channel.enabled ? t('enabledTooltip') : t('disabledTooltip')}</TooltipContent>
                        </Tooltip>
                    </div>
                </article>
            </MorphingDialogTrigger>

            <MorphingDialogContainer>
                <MorphingDialogContent className="w-full bg-card text-card-foreground px-4 py-3 rounded-3xl max-h-[92vh] overflow-y-auto md:max-w-6xl max-md:fixed max-md:inset-0 max-md:max-w-none max-md:h-[100dvh] max-md:max-h-none max-md:rounded-none max-md:pt-0 max-md:pb-0 max-md:overscroll-contain">
                    <CardContent channel={channel} stats={stats} />
                </MorphingDialogContent>
            </MorphingDialogContainer>
        </MorphingDialog>
    );
}
