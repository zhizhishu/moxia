'use client';

import { useMemo } from 'react';
import { Gauge } from 'lucide-react';
import type { RelayLog } from '@/api/endpoints/log';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { assessThroughput, throughputEndpointEligible, throughputOutputIsEstimated, throughputReasonLabelKey } from '../throughput';
import type { CardTranslations } from './presentation';

// 主徽标只有一条口径：诚实全程均速（输出 token ÷ 总耗时）。不再给约值加约等前缀，也不按
// 窗口在「首字后」/「全程」两套公式之间暗切。首字后生成速度只进气泡当参考（窗口可
// 采信时才列）。算不出来就给中性「TPS —」+ 原因，不拿 0 冒充速度。
// 图/视频/音频/向量/审核/重排与连通性测试不出徽标：token 数不是生成量。
export function useThroughputBadge(log: RelayLog, isModelTest: boolean, requestEndpoint: string, t: CardTranslations) {
    const tpsAssessment = useMemo(() => assessThroughput(log), [log]);
    const tpsEstimated = useMemo(() => throughputOutputIsEstimated(log), [log]);
    const tpsEligible = useMemo(() => !isModelTest && throughputEndpointEligible(requestEndpoint), [isModelTest, requestEndpoint]);
    const tpsValue = tpsAssessment.available ? `${tpsAssessment.text} ${t('tpsUnit')}` : '—';
    const tpsPrimaryTitle = tpsAssessment.available ? `${t('tps')} ${tpsValue} · ${t('tpsHintOverall')}` : `${t('tps')} — · ${t('tpsUnavailableHint')}`;
    // 悬停也要能看到合格的「首字后」参考值（原生 title 走悬停，气泡走点击）。
    const tpsTitle = tpsAssessment.available && tpsAssessment.generation
        ? `${tpsPrimaryTitle} · ${t('tps')} ${tpsAssessment.generation.text} ${t('tpsUnit')} · ${t('tpsHintGen')}`
        : tpsPrimaryTitle;
    return tpsEligible ? (
        <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
            <span className="text-muted-foreground/60">·</span>
            <Popover>
                <PopoverTrigger asChild>
                    <button type="button" onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}
                        title={tpsTitle} className="inline-flex min-w-0 shrink-0 cursor-pointer items-center rounded-full bg-transparent p-0 text-left outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
                        <Badge variant="outline" className={cn(
                            'min-w-0 gap-1 overflow-visible whitespace-normal border-border/60 bg-muted/30 px-2 py-0 text-xs text-muted-foreground',
                            tpsAssessment.available ? 'font-medium tabular-nums' : 'font-normal',
                        )}>
                            <Gauge className="size-3 shrink-0 opacity-70" />
                            <span>{tpsAssessment.available ? `${t('tps')} ${tpsValue}` : `${t('tps')} —`}</span>
                        </Badge>
                    </button>
                </PopoverTrigger>
                <PopoverContent align="start" className="w-72 space-y-2 p-3 text-xs" onClick={(e) => e.stopPropagation()}>
                    {tpsAssessment.available ? (
                        <>
                            <p className="font-medium text-foreground">{t('tps')} {tpsValue}</p>
                            <p className="text-[11px] leading-5 text-muted-foreground">{t('tpsHintOverall')}</p>
                            {tpsAssessment.generation ? (
                                <p className="text-[11px] leading-5 text-muted-foreground">
                                    {t('tps')} {tpsAssessment.generation.text} {t('tpsUnit')} · {t('tpsHintGen')}
                                </p>
                            ) : (
                                <p className="text-[11px] leading-5 text-muted-foreground">
                                    {tpsAssessment.generationReason ? t(throughputReasonLabelKey(tpsAssessment.generationReason)) : ''}
                                </p>
                            )}
                            {tpsEstimated && <p className="text-[11px] leading-5 text-muted-foreground">{t('tpsEstimateCaveat')}</p>}
                        </>
                    ) : (
                        <>
                            <p className="font-medium text-foreground">{t('tps')} —</p>
                            <p className="text-[11px] leading-5 text-muted-foreground">{t('tpsUnavailableHint')}</p>
                            <p className="text-[11px] leading-5 text-foreground">{t(throughputReasonLabelKey(tpsAssessment.reason))}</p>
                        </>
                    )}
                </PopoverContent>
            </Popover>
        </span>
    ) : null;
}
