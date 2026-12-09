'use client';

import { ListChecks } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { accessPlanText } from '../text';

export type RouteCanvasEmptyProps = {
    /** 全部规则行数（含待配）：0 = 方案里真的没有规则，不是被筛选筛空。 */
    ruleCount: number;
    /** 原始待配规则数（一行目标都没有）。 */
    pendingCount: number;
    /** 搜索 / 按模型命中的待配规则数。 */
    matchedCount: number;
    /** 映射带当前是否有内容：全空但有独立映射时，指引和映射要同时看得见。 */
    mappingsVisible: boolean;
    onOpenPending: () => void;
    onOpenJson?: () => void;
};

/**
 * 主图没有可画线路时的指引条（不占满画布，映射带照旧显示在下面）。三种情况严格分开：
 * - 真的没有规则 → 原样说「还没有路由」并给出 JSON 入口；
 * - 全待配（ruleCount === pendingCount）→ 整方案确实只有待配，明确说清并一键打开同一受控收纳；
 * - 混合方案被筛空 → 只是「没有符合当前筛选的已绑定线路」：有命中待配就给 CTA，
 *   一条都没命中就只说筛选无结果（顶栏入口始终在，不用这里再喊补渠道）。
 * 「补一条线路才有拓扑」只在一条已绑定线路都没有时出现，混合被筛空时不许误称。
 */
export function RouteCanvasEmpty({
    ruleCount, pendingCount, matchedCount, mappingsVisible, onOpenPending, onOpenJson,
}: RouteCanvasEmptyProps) {
    const t = accessPlanText;
    const noRules = ruleCount === 0;
    const allPending = !noRules && ruleCount === pendingCount;
    const showJson = noRules && Boolean(onOpenJson);
    // 映射带是眼下唯一能看的东西，才说「补一条线路后才会出现路由拓扑」。
    const onlyMappings = mappingsVisible && (noRules || allPending);
    const pendingCta = !noRules && pendingCount > 0 && (allPending || matchedCount > 0);
    const hint = noRules
        ? t('routes.canvasEmpty')
        : allPending
            ? t('routes.pendingOnlyHint')
            : (matchedCount > 0 ? t('routes.filteredNoBoundHit') : t('routes.filterEmpty'));
    return (
        <div className="flex flex-col items-center gap-2 border-b border-border/70 px-3 py-4 text-center text-xs text-muted-foreground">
            <p className="min-w-0">{hint}</p>
            {onlyMappings ? <p className="min-w-0">{t('routes.mappingsOnlyHint')}</p> : null}
            {pendingCta || showJson ? (
                <div className="flex flex-wrap items-center justify-center gap-2">
                    {pendingCta ? (
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl border-amber-500/50 text-amber-700 hover:bg-amber-500/10 dark:text-amber-300"
                            onClick={() => onOpenPending()}
                        >
                            <ListChecks className="size-4" />
                            <span className="min-w-0 truncate">
                                {matchedCount > 0
                                    ? t('routes.pendingMatchedAction', { count: matchedCount })
                                    : t('routes.pendingAction', { count: pendingCount })}
                            </span>
                        </Button>
                    ) : null}
                    {showJson && onOpenJson ? (
                        <Button type="button" variant="outline" size="sm" className="rounded-xl" onClick={() => onOpenJson?.()}>
                            {t('routes.batchButtonHint')}
                        </Button>
                    ) : null}
                </div>
            ) : null}
        </div>
    );
}
