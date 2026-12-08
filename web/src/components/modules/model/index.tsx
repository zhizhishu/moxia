'use client';

import { useMemo, useState } from 'react';
import { useModelList } from '@/api/endpoints/model';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { ModelItem } from './Item';
import { PlanPricingBar } from './plan-pricing-bar';
import { ModelPriceCatalog } from './PriceCatalog';
import { useSearchStore, useToolbarViewOptionsStore } from '@/components/modules/toolbar';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';

// 容器宽度：<560 单列；560–839 两列；>=840 稳定三列（900–1020 容器时卡片约 280–330px）。
const GRID_COLUMNS = { default: 1, xs: 2, md: 3 } as const;

export function Model() {
    const { data: models } = useModelList();
    const pageKey = 'model' as const;
    const searchTerm = useSearchStore((s) => s.getSearchTerm(pageKey));
    const layout = useToolbarViewOptionsStore((s) => s.getLayout(pageKey));
    const sortOrder = useToolbarViewOptionsStore((s) => s.getSortOrder(pageKey));
    const filter = useToolbarViewOptionsStore((s) => s.modelFilter);

    // 方案价预览：选中哪一档只活在本页（默认 null = 原价），不落库、不影响任何价格。
    const [selectedPlanId, setSelectedPlanId] = useState<number | null>(null);
    const { data: plans = [] } = useAccessPlanList();
    // 只认「仍然启用」的那一档：方案被停用/删掉后自动回落到原价，不留一个不参与计费的假预览。
    const selectedPlan = useMemo(
        () => (selectedPlanId == null ? null : plans.find((plan) => plan.id === selectedPlanId && plan.enabled) ?? null),
        [plans, selectedPlanId],
    );

    const sortedModels = useMemo(() => {
        if (!models) return [];
        return [...models].sort((a, b) =>
            sortOrder === 'asc' ? a.name.localeCompare(b.name) : b.name.localeCompare(a.name)
        );
    }, [models, sortOrder]);

    const visibleModels = useMemo(() => {
        const term = searchTerm.toLowerCase().trim();
        const byName = !term ? sortedModels : sortedModels.filter((m) => m.name.toLowerCase().includes(term));
        // 优先用后端 priced（计费口径真值：零占位行回落价库后仍算有价）；
        // 老后端不带 priced 时退回本地价格求和。
        const hasPricing = (model: (typeof byName)[number]) =>
            model.priced ?? (model.input + model.output + model.cache_read + model.cache_write + (model.per_call ?? 0) > 0);

        if (filter === 'priced') {
            return byName.filter(hasPricing);
        }
        if (filter === 'free') {
            return byName.filter((m) => !hasPricing(m));
        }

        return byName;
    }, [sortedModels, searchTerm, filter]);

    return (
        // 手机卡片铺满整行：两个子块都显式 min-w-0 w-full，不靠子元素自身宽度满开；
        // 底部安全距/滚动由共享 VirtualizedGrid 负责，这里不加根 pb。
        <div className="flex h-full min-h-0 w-full flex-col gap-3 overflow-hidden">
            <div className="w-full min-w-0 shrink-0">
                <ModelPriceCatalog />
            </div>
            {/* 方案条自己整条不渲染（一档启用方案都没有时）：不包一层空 div，免得白占一个 gap 位。 */}
            <PlanPricingBar selectedPlanId={selectedPlanId} onSelectPlan={setSelectedPlanId} />
            <div className="min-h-0 w-full min-w-0 flex-1">
                <VirtualizedGrid
                    items={visibleModels}
                    layout={layout}
                    columns={GRID_COLUMNS}
                    estimateItemHeight={112}
                    getItemKey={(model) => `model-${model.name}`}
                    scrollClassName="rounded-none"
                    renderItem={(model) => <ModelItem model={model} layout={layout} plan={selectedPlan} />}
                />
            </div>
        </div>
    );
}
