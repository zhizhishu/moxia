'use client';
import { HLWY_AXIS_TICKS, HLWY_CHART_HEIGHT, hlwyBarHeightPx, hlwyBinRange, type HlwyComparisonView } from './hlwy';

export function DistributionChart({ view }: { view: HlwyComparisonView }) {
    if (view.bins.length === 0) {
        return <p className="text-[11px] text-muted-foreground">报告里没有可用的分布数据，不画图。</p>;
    }
    // 缩放用的最大值不含 0；全部为 0 时每根柱子都是 0 高，不画假的 1px。
    const scale = view.bins.reduce((max, bin) => Math.max(max, bin.run, bin.baseline ?? 0), 0);
    const hasBaseline = view.bins.some((bin) => bin.baseline !== null);
    return (
        <div>
            <div
                className="flex items-end gap-[1px]"
                style={{ height: `${HLWY_CHART_HEIGHT}px` }}
                role="img"
                aria-label="本渠道与基准的 36 段数字分布对比"
            >
                {view.bins.map((bin, index) => (
                    <div
                        key={bin.from}
                        className="flex h-full min-w-0 flex-1 items-end gap-[1px]"
                        title={`${hlwyBinRange(index).label} 区间`}
                    >
                        <div
                            data-series="run"
                            className="w-1/2 rounded-t-sm bg-primary"
                            style={{ height: `${hlwyBarHeightPx(bin.run, scale)}px` }}
                        />
                        {/* 基准没这一段数据就干脆不画：画一根 0 高的柱子会被读成「基准里没有」。 */}
                        {bin.baseline !== null && (
                            <div
                                data-series="baseline"
                                className="w-1/2 rounded-t-sm bg-muted-foreground/40"
                                style={{ height: `${hlwyBarHeightPx(bin.baseline, scale)}px` }}
                            />
                        )}
                    </div>
                ))}
            </div>
            <div className="relative mt-1 h-3 text-[10px] tabular-nums text-muted-foreground">
                {HLWY_AXIS_TICKS.map((tick) => (
                    <span
                        key={tick.digit}
                        className="absolute top-0 whitespace-nowrap"
                        style={{
                            left: `${tick.pct}%`,
                            transform:
                                tick.pct === 0
                                    ? 'none'
                                    : tick.pct === 100
                                      ? 'translateX(-100%)'
                                      : 'translateX(-50%)',
                        }}
                    >
                        {tick.digit}
                    </span>
                ))}
            </div>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                <span className="flex items-center gap-1">
                    <span className="inline-block h-2 w-2 rounded-sm bg-primary" />本渠道
                </span>
                {hasBaseline && (
                <span className="flex items-center gap-1">
                        <span className="inline-block h-2 w-2 rounded-sm bg-muted-foreground/40" />主对照基准
                    </span>
                )}
                <span>横轴是数字 1–355 的位置，36 段，每段占比</span>
            </div>
            <details className="mt-1.5 rounded-lg bg-muted/30 px-2 py-1.5">
                <summary className="cursor-pointer list-none text-[11px] font-medium text-muted-foreground">
                    看数字表（36 段，共 355 个数）
                </summary>
                <table className="mt-1.5 w-full table-fixed border-collapse text-[11px] break-all">
                    <thead>
                        <tr className="text-muted-foreground">
                            <th className="py-1 text-left font-medium">区间</th>
                            <th className="py-1 text-right font-medium">本渠道</th>
                            <th className="py-1 text-right font-medium">基准</th>
                        </tr>
                    </thead>
                    <tbody>
                        {view.bins.map((bin, index) => (
                            <tr key={bin.from} className="border-t border-border/60">
                                <td className="py-0.5">{hlwyBinRange(index).label}</td>
                                <td className="py-0.5 text-right">{(bin.run * 100).toFixed(1)}%</td>
                                <td className="py-0.5 text-right">
                                    {bin.baseline === null ? '—' : `${(bin.baseline * 100).toFixed(1)}%`}
                                </td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            </details>
        </div>
    );
}
