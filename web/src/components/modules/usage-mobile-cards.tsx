'use client';

import { ChevronDown, ChevronRight } from 'lucide-react';
import { CostBar } from '@/components/modules/dashboard/parts';

/** 桌面九列表格的一格值：手机卡片复用同一份格式化结果，口径不会分叉。 */
export interface UsageMobileCellValues {
    requests: string;
    input: string;
    output: string;
    cacheHit: string;
    cacheWrite: string;
    hitRate: string;
    cost: string;
    /** 占总花费比例；分母不合法时 null（显示 “—”）。 */
    share: number | null;
}

export interface UsageMobileLabels {
    requests: string;
    input: string;
    output: string;
    cacheHit: string;
    cacheWrite: string;
    hitRate: string;
    cost: string;
    costShare: string;
}

export interface UsageMobileModel {
    id: string;
    name: string;
    cells: UsageMobileCellValues;
}

export interface UsageMobileRow {
    id: string;
    name: string;
    expandable: boolean;
    open: boolean;
    cells: UsageMobileCellValues;
    models: UsageMobileModel[];
}

function shareText(share: number | null): string {
    return share === null ? '—' : `${(share * 100).toFixed(1)}%`;
}

function ShareRow({ share, label }: { share: number | null; label: string }) {
    return (
        <div className="mt-2 flex min-w-0 items-center gap-2 text-xs text-muted-foreground">
            <span className="shrink-0">{label}</span>
            <CostBar ratio={share ?? 0} className="min-w-0 flex-1" />
            <span className="w-12 shrink-0 text-right tabular-nums">{shareText(share)}</span>
        </div>
    );
}

/** 八个指标两列铺开：标签与数字都可换行，长数字不会被裁掉。 */
function MetricGrid({ cells, labels }: { cells: UsageMobileCellValues; labels: UsageMobileLabels }) {
    const entries: [string, string][] = [
        [labels.requests, cells.requests],
        [labels.input, cells.input],
        [labels.output, cells.output],
        [labels.cacheHit, cells.cacheHit],
        [labels.cacheWrite, cells.cacheWrite],
        [labels.hitRate, cells.hitRate],
    ];
    return (
        <dl className="mt-2 grid grid-cols-2 gap-x-4 gap-y-1 text-xs">
            {entries.map(([label, value]) => (
                <div key={label} className="flex min-w-0 items-baseline justify-between gap-1">
                    <dt className="shrink-0 text-muted-foreground">{label}</dt>
                    <dd className="min-w-0 break-words text-right font-medium tabular-nums [overflow-wrap:anywhere]">{value}</dd>
                </div>
            ))}
        </dl>
    );
}

/**
 * 用量报表的手机视图（< md）：一张卡就是原来的一行，展开子模型的能力与桌面表格一致。
 * 纯展示组件：数据、文案和展开状态都由 usage.tsx 计算并传入，避免两套口径。
 */
export function UsageMobileCards({ rows, labels, emptyText, onToggle, disabled = false }: {
    rows: UsageMobileRow[];
    labels: UsageMobileLabels;
    emptyText: string;
    onToggle: (id: string, open: boolean) => void;
    /** 报表刷新在途时与桌面表一致：展开按钮不可点。 */
    disabled?: boolean;
}) {
    return (
        <section data-usage-mobile="true" className="space-y-2 p-2 md:hidden">
            {rows.length === 0 ? (
                <p className="p-8 text-center text-sm text-muted-foreground">{emptyText}</p>
            ) : null}
            {rows.map((row) => (
                <article key={row.id} className="min-w-0 rounded-2xl border border-border bg-card p-3 shadow-sm">
                    <div className="flex min-w-0 items-start justify-between gap-2">
                        {row.expandable ? (
                            <button
                                type="button"
                                disabled={disabled}
                                aria-expanded={row.open}
                                onClick={() => onToggle(row.id, row.open)}
                                className="flex min-h-11 min-w-0 flex-1 items-center gap-1 text-left text-sm font-semibold"
                            >
                                {row.open ? <ChevronDown className="size-4 shrink-0" /> : <ChevronRight className="size-4 shrink-0" />}
                                <span className="min-w-0 break-words">{row.name}</span>
                            </button>
                        ) : (
                            <span className="min-w-0 flex-1 break-words text-sm font-semibold">{row.name}</span>
                        )}
                        <span className="shrink-0 text-right">
                            <span className="sr-only">{labels.cost}</span>
                            <span className="text-sm font-semibold tabular-nums">{row.cells.cost}</span>
                        </span>
                    </div>
                    <MetricGrid cells={row.cells} labels={labels} />
                    <ShareRow share={row.cells.share} label={labels.costShare} />
                    {row.open && row.models.length > 0 ? (
                        <div className="mt-2 space-y-2 border-t border-border/60 pt-2">
                            {row.models.map((model) => (
                                <div key={model.id} className="min-w-0 text-xs text-muted-foreground">
                                    <div className="flex min-w-0 items-baseline justify-between gap-2">
                                        <span className="min-w-0 break-words">↳ {model.name}</span>
                                        <span className="shrink-0 font-medium tabular-nums text-foreground">{model.cells.cost}</span>
                                    </div>
                                    <MetricGrid cells={model.cells} labels={labels} />
                                    <ShareRow share={model.cells.share} label={labels.costShare} />
                                </div>
                            ))}
                        </div>
                    ) : null}
                </article>
            ))}
        </section>
    );
}
