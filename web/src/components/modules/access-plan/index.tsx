'use client';

import { useMemo, useState } from 'react';
import { Loader2, RefreshCw } from 'lucide-react';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { useChannelList } from '@/api/endpoints/channel';
import { useModelChannelList, useModelList } from '@/api/endpoints/model';
import { useAuthStore } from '@/api/endpoints/user';
import { PageWrapper } from '@/components/common/PageWrapper';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { isPlanListReady } from './create-plan-guard';
import { apiErrorMessage, planTitle, sortedPlans } from './helpers';
import { accessPlanText } from './text';
import type { ChannelModelMapping } from './types';
import { CreatePlanPanel } from './components/create-plan-panel';
import { GlobalRouteModeSelect } from './components/global-route-mode-select';
import { PlanChannelsDialog } from './components/plan-channels-dialog';
import { PlanSettingsDialog } from './components/plan-settings-dialog';
import { PlanMultiplierPopover } from './components/plan-multiplier-popover';
import { RouteTargetsEditor } from './components/route-targets-editor';

export function AccessPlan() {
    const t = accessPlanText;
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    const {
        data: planData,
        isLoading,
        isFetching,
        error,
        isSuccess,
        refetch,
    } = useAccessPlanList();
    const plans = planData ?? [];
    // 列表未成功前，“0 个方案”只是 data 默认值，不是真的没有方案：
    // 新建入口保持禁用，避免拿加载中 / 失败的空列表去抢默认方案。
    const listReady = isPlanListReady({ isSuccess, hasData: planData !== undefined });
    const { data: channelData = [] } = useChannelList();
    const { data: modelData = [] } = useModelList();
    const {
        data: channelModels = [],
        isFetched: channelModelsFetched,
        error: channelModelsError,
    } = useModelChannelList();
    const channelModelsReady = channelModelsFetched && !channelModelsError;
    const orderedPlans = useMemo(() => sortedPlans(plans), [plans]);
    const [selectedId, setSelectedId] = useState<number | null>(null);

    const selectedPlan = orderedPlans.find((plan) => plan.id === selectedId) ?? orderedPlans[0] ?? null;
    const activeSelectedId = selectedPlan?.id ?? null;
    const channels = useMemo(() => (
        channelData.map((channel) => ({ id: channel.raw.id, name: channel.raw.name, enabled: channel.raw.enabled }))
    ), [channelData]);
    // 从各渠道非空 model_mapping 合成"客户端名→上游名"的只读映射行（供画布底部映射带展示）。
    // 停用渠道不进这张表：它本来就不会被选路，画出来只会让人以为还能用。
    const channelMappings = useMemo<ChannelModelMapping[]>(() => {
        const out: ChannelModelMapping[] = [];
        for (const channel of channelData) {
            const channelEnabled = channel.raw.enabled !== false;
            if (!channelEnabled) continue;
            const mapping = channel.raw.model_mapping;
            if (!mapping || typeof mapping !== 'object' || Array.isArray(mapping)) continue;
            for (const [fromModel, toModel] of Object.entries(mapping)) {
                const from = typeof fromModel === 'string' ? fromModel.trim() : '';
                const to = typeof toModel === 'string' ? toModel.trim() : '';
                if (!from || !to) continue;
                out.push({
                    channelId: channel.raw.id,
                    channelName: channel.raw.name,
                    channelEnabled,
                    fromModel: from,
                    toModel: to,
                });
            }
        }
        return out.sort((a, b) => {
            const byFrom = a.fromModel.localeCompare(b.fromModel);
            return byFrom !== 0 ? byFrom : a.channelId - b.channelId;
        });
    }, [channelData]);
    const modelNames = useMemo(() => (
        Array.from(new Set(modelData.map((model) => cleanOneMillionModelName(model.name)).filter(Boolean)))
            .sort((a, b) => a.localeCompare(b))
    ), [modelData]);

    if (!isAdmin) return null;

    return (
        <PageWrapper className="h-full min-h-0 rounded-t-3xl [&>*]:h-full [&>*]:min-h-0">
            {/* 手机上整页一起滚（画布才能拿到接近一屏的高度）；宽屏照旧固定、编辑区内部滚。
                底部安全距只在实际滚动的那个容器上给一次：<sm 是本容器滚（用 --mobile-nav-height），
                sm+ 换成 RouteTargetsEditor 内部滚，本容器让回 sm:pb-0，不叠两层底距。 */}
            <div className="flex h-full min-h-0 flex-col gap-2 overflow-y-auto overscroll-contain pb-[calc(var(--mobile-nav-height)+1rem)] sm:overflow-hidden sm:pb-0">
                {/* 顶栏两段：第一段＝方案切换（含状态），第二段＝默认分配方式 + 新建 + 设置。手机各占一行，不再堆成一大块。 */}
                <div className="shrink-0 rounded-2xl border border-border/70 bg-card/70 p-2 shadow-sm">
                    <div className="flex flex-col gap-2 lg:flex-row lg:items-center lg:justify-between">
                        <div className="flex min-w-0 flex-1 items-center gap-2">
                            <span className="hidden shrink-0 px-1 text-xs font-medium text-muted-foreground sm:inline">{t('routes.planLabel')}</span>
                            <SearchableSelect
                                value={activeSelectedId != null ? String(activeSelectedId) : ''}
                                onValueChange={(value) => setSelectedId(Number(value))}
                                options={orderedPlans.map((plan) => ({
                                    value: String(plan.id),
                                    label: planTitle(plan),
                                    keywords: `${plan.slug ?? ''} ${plan.display_name ?? ''}`,
                                }))}
                                placeholder={listReady
                                    ? (orderedPlans.length === 0 ? t('list.empty') : t('list.selectOrCreate'))
                                    : (isLoading ? t('list.title') : t('list.unavailable'))}
                                searchPlaceholder={t('routes.planSearch')}
                                emptyText={t('routes.planSearchEmpty')}
                                disabled={orderedPlans.length === 0}
                                className="h-9 min-w-0 max-w-full flex-1 sm:max-w-[22rem]"
                            />
                            {selectedPlan && <PlanMultiplierPopover key={selectedPlan.id} plan={selectedPlan} plans={orderedPlans} />}
                            {selectedPlan ? (
                                // 方案级线路数只在这里渲染一份：手机上（编辑器顶栏的重复计数已删）也看得见，
                                // 默认 / 启用这两个状态徽章仍然只在 md+ 出现，不挤掉方案选择器和倍率。
                                <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                                    {selectedPlan.is_default && <Badge className="hidden rounded-full md:inline-flex">{t('status.default')}</Badge>}
                                    <Badge variant={selectedPlan.enabled ? 'secondary' : 'outline'} className="hidden rounded-full md:inline-flex">
                                        {selectedPlan.enabled ? t('status.enabled') : t('status.disabled')}
                                    </Badge>
                                    <Badge variant="outline" className="shrink-0 whitespace-nowrap rounded-full px-1.5 text-[10px] md:px-2 md:text-xs">
                                        {t('routes.targetCount', { count: selectedPlan.route_targets.length })}
                                    </Badge>
                                </div>
                            ) : null}
                        </div>

                        {/* 第二段：默认分配方式 + 新建 + 设置，紧凑一行（窄屏自动折行、不挤压方案选择）。 */}
                        <div className="flex min-w-0 flex-wrap items-center gap-2 lg:justify-end">
                            <GlobalRouteModeSelect className="min-w-0" />
                            <CreatePlanPanel plans={orderedPlans} listReady={listReady} onCreated={setSelectedId} />
                            {selectedPlan ? (
                                <PlanChannelsDialog
                                    key={`channels-${selectedPlan.id}`}
                                    plan={selectedPlan}
                                    channels={channels}
                                    channelModels={channelModels}
                                    channelMappings={channelMappings}
                                />
                            ) : null}
                            {selectedPlan ? (
                                <PlanSettingsDialog
                                    key={`settings-${selectedPlan.id}`}
                                    plan={selectedPlan}
                                    plans={orderedPlans}
                                    modelNames={modelNames}
                                />
                            ) : null}
                        </div>
                    </div>

                    {error ? (
                        <div className="mt-2 flex min-w-0 flex-wrap items-center gap-2 rounded-xl border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                            <span className="min-w-0 break-words">{t('list.loadFailed')}: {apiErrorMessage(error)}</span>
                            <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                className="rounded-xl"
                                disabled={isFetching}
                                onClick={() => void refetch()}
                            >
                                {isFetching ? <Loader2 className="size-4 animate-spin" /> : <RefreshCw className="size-4" />}
                                <span className="min-w-0 truncate">{t('list.retry')}</span>
                            </Button>
                        </div>
                    ) : null}
                    {isLoading ? (
                        <div className="mt-2 flex items-center gap-2 px-1 text-xs text-muted-foreground">
                            <Loader2 className="size-4 animate-spin" />
                            {t('list.title')}
                        </div>
                    ) : null}
                </div>

                {selectedPlan ? (
                    <RouteTargetsEditor
                        // 只按方案 id 换实例，绝不能带随保存变化的字段（会重挂载画布、视口跳回 fit-all）。
                        // 服务器数据刷新由 RouteTargetsEditor 内部按路由内容原地同步。
                        key={`routes-${selectedPlan.id}`}
                        plan={selectedPlan}
                        channels={channels}
                        channelMappings={channelMappings}
                        modelNames={modelNames}
                        channelModels={channelModels}
                        channelModelsReady={channelModelsReady}
                    />
                ) : (
                    <div className="flex min-h-0 flex-1 items-center justify-center rounded-3xl border border-dashed border-border bg-card p-8 text-center text-sm text-muted-foreground">
                        {listReady ? t('list.selectOrCreate') : (isLoading ? t('list.title') : t('list.unavailable'))}
                    </div>
                )}
            </div>
        </PageWrapper>
    );
}
