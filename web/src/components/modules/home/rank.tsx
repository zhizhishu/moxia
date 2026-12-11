'use client';

import { useMemo } from 'react';
import { useTranslations } from 'next-intl';
import { TrendingUp } from 'lucide-react';
import type { StatsModelRankFormatted } from '@/api/endpoints/stats';
import { Tabs, TabsList, TabsTrigger, TabsContents, TabsContent } from '@/components/animate-ui/components/animate/tabs';
import { useHomeViewStore, type RankSortMode } from '@/components/modules/home/store';
import { useHomeStatsModelRank } from './use-home-stats';

export function Rank() {
    const { data: modelRankData, isPending, isError } = useHomeStatsModelRank();
    const t = useTranslations('home.rank');
    // 吞吐中位数的文案键在 home.modelHealth（与模型健康卡同一份，不另造一个）。
    const tHealth = useTranslations('home.modelHealth');
    const rankSortMode = useHomeViewStore((state) => state.rankSortMode);
    const setRankSortMode = useHomeViewStore((state) => state.setRankSortMode);

    const rankedByCost = useMemo<StatsModelRankFormatted[]>(() => {
        if (!modelRankData) return [];
        return [...modelRankData].sort((a, b) => b.total_cost.raw - a.total_cost.raw);
    }, [modelRankData]);

    const rankedByCount = useMemo<StatsModelRankFormatted[]>(() => {
        if (!modelRankData) return [];
        return [...modelRankData].sort((a, b) => b.request_count.raw - a.request_count.raw);
    }, [modelRankData]);

    const rankedByTokens = useMemo<StatsModelRankFormatted[]>(() => {
        if (!modelRankData) return [];
        return [...modelRankData].sort((a, b) => b.total_token.raw - a.total_token.raw);
    }, [modelRankData]);

    const renderList = (models: StatsModelRankFormatted[], mode: RankSortMode) => {
        if (isPending) {
            return (
                <div className="flex flex-col items-center justify-center py-8 text-muted-foreground">
                    <p className="text-sm">{t('loading')}</p>
                </div>
            );
        }
        if (isError) {
            return (
                <div className="flex flex-col items-center justify-center py-8 text-muted-foreground">
                    <p className="text-sm">{t('loadFailed')}</p>
                </div>
            );
        }
        if (models.length === 0) {
            return (
                <div className="flex flex-col items-center justify-center py-8 text-muted-foreground">
                    <TrendingUp className="w-12 h-12 mb-3 opacity-30" />
                    <p className="text-sm">{t('noData')}</p>
                </div>
            );
        }

        return (
            <div className="space-y-3 sm:max-h-[300px] sm:overflow-y-auto">
                {models.map((model, index) => {
                    const rank = index + 1;
                    // 只给前 12 行做错峰入场：再多的行在滚动区外，给它们入场只会白跑动画。
                    const revealed = index < 12;

                    return (
                        <div
                            key={model.model}
                            data-reveal={revealed ? '' : undefined}
                            style={revealed ? { animationDelay: `${Math.min(index, 8) * 40}ms` } : undefined}
                            className={'flex items-center gap-3 rounded-2xl p-3 transition-colors hover:bg-accent/5' + (revealed ? ' animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] motion-reduce:animate-none' : '')}
                        >
                            <div className="w-8 h-8 rounded-lg flex items-center justify-center font-bold text-sm tabular-nums shrink-0 bg-muted/40">
                                {rank}
                            </div>

                            <div className="flex-1 min-w-0">
                                <p className="font-medium text-sm truncate">{model.model}</p>
                                <div className="mt-1 flex items-center gap-1 text-xs text-muted-foreground">
                                    <span>{tHealth('avgThroughput')}</span>
                                    <span>
                                        {/* API 侧已把无样本格式化为 '--'：只有 '--' 不带单位，有效值才带 tok/s。 */}
                                        {model.avg_throughput === '--' ? '--' : `${model.avg_throughput} tok/s`}
                                    </span>
                                </div>
                                {mode === 'count' && (() => {
                                    const successCount = model.request_success.raw;
                                    const failedCount = model.request_failed.raw;
                                    const totalCount = successCount + failedCount;
                                    const successRate = totalCount > 0 ? (successCount / totalCount) * 100 : 0;

                                    return (
                                        <div className="flex items-center gap-1 text-xs text-muted-foreground mt-1">
                                            <span>{t('successRate')}:</span>
                                            <span>{successRate.toFixed(1)}%</span>
                                        </div>
                                    );
                                })()}
                            </div>

                            <div className="flex items-center gap-1 text-right shrink-0">
                                {mode === 'count' ? (
                                    <div className="flex items-center gap-1 text-sm font-medium tabular-nums">
                                        <span className="text-accent">
                                            {model.request_success.formatted.value}
                                            <span className="text-xs text-muted-foreground">
                                                {model.request_success.formatted.unit}
                                            </span>
                                        </span>
                                        <span className="text-muted-foreground/40 font-light">/</span>
                                        <span className="text-destructive">
                                            {model.request_failed.formatted.value}
                                            <span className="text-xs text-muted-foreground">
                                                {model.request_failed.formatted.unit}
                                            </span>
                                        </span>
                                    </div>
                                ) : mode === 'tokens' ? (
                                    <span className="font-semibold text-base">
                                        {model.total_token.formatted.value}
                                        <span className="text-xs text-muted-foreground">
                                            {model.total_token.formatted.unit}
                                        </span>
                                    </span>
                                ) : (
                                    <span className="font-semibold text-base">
                                        {model.total_cost.formatted.value}
                                        <span className="text-xs text-muted-foreground">
                                            {model.total_cost.formatted.unit}
                                        </span>
                                    </span>
                                )}
                            </div>
                        </div>
                    );
                })}
            </div>
        );
    };

    return (
        <div className="rounded-3xl bg-card text-card-foreground border border-border p-4 shadow-sm">
            <Tabs value={rankSortMode} onValueChange={(value) => setRankSortMode(value as RankSortMode)}>
                <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
                    <h3 className="font-semibold text-base">{t('title')}</h3>
                    <TabsList>
                        <TabsTrigger value="cost">{t('sortByCost')}</TabsTrigger>
                        <TabsTrigger value="count">{t('sortByCount')}</TabsTrigger>
                        <TabsTrigger value="tokens">{t('sortByTokens')}</TabsTrigger>
                    </TabsList>
                </div>
                <TabsContents>
                    <TabsContent value="cost">
                        {renderList(rankedByCost, 'cost')}
                    </TabsContent>
                    <TabsContent value="count">
                        {renderList(rankedByCount, 'count')}
                    </TabsContent>
                    <TabsContent value="tokens">
                        {renderList(rankedByTokens, 'tokens')}
                    </TabsContent>
                </TabsContents>
            </Tabs>
        </div>
    );
}
