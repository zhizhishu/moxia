import { HLWY_BIN_COUNT, HLWY_MAX_DIGIT, DIST_LENGTH } from './hlwy-types';
import { intOrNull } from './hlwy-primitives';
export function hlwyBinShares(distribution: number[] | null): number[] {
    if (!distribution || distribution.length !== DIST_LENGTH) return [];
    const shares: number[] = [];
    for (let i = 0; i < HLWY_BIN_COUNT - 1; i += 1) {
        const from = i * 10;
        let sum = 0;
        for (let j = from; j < from + 10; j += 1) sum += distribution[j];
        shares.push(sum);
    }
    let tail = 0;
    for (let j = (HLWY_BIN_COUNT - 1) * 10; j < DIST_LENGTH; j += 1) tail += distribution[j];
    shares.push(tail);
    return shares;
}

/** 分箱区间文案，例如 `1–10` / `351–355`。 */
export function hlwyBinRange(index: number): { from: number; to: number; label: string } {
    const from = index * 10 + 1;
    const to = index === HLWY_BIN_COUNT - 1 ? HLWY_MAX_DIGIT : from + 9;
    return { from, to, label: `${from}–${to}` };
}

/** 分布图的高度（px）；360px 宽的手机上也要读得出来，所以不能太矮。 */
export const HLWY_CHART_HEIGHT = 80;

/**
 * 一根柱子的像素高。
 *
 * 两条硬规矩：
 *  - 份额为 0 时高度就是 0——画一个 1px 的伪正数柱子等于无中生有；
 *  - 份额大于 0 时至少 1px——不然 0.1% 的尾巴在屏幕上直接消失，看着就像没有。
 * 缺值（null）由调用方决定根本不渲染柱子，不交给本函数处理。
 */
export function hlwyBarHeightPx(share: number, maxShare: number, height: number = HLWY_CHART_HEIGHT): number {
    if (!Number.isFinite(share) || share <= 0) return 0;
    if (!Number.isFinite(maxShare) || maxShare <= 0) return 0;
    const raw = Math.round((share / maxShare) * height);
    return raw < 1 ? 1 : raw;
}

/** 横轴刻度：数字 1 / 100 / 200 / 355 在 355 格里的位置（百分比）。 */
export const HLWY_AXIS_TICKS: { digit: number; pct: number }[] = [1, 100, 200, HLWY_MAX_DIGIT].map((digit) => ({
    digit,
    pct: ((digit - 1) / (HLWY_MAX_DIGIT - 1)) * 100,
}));

/** 由有效数字直接数出分布（与后端 parse 侧同口径：count/total）。 */
export function distributionFromNumbers(numbers: number[] | null): number[] | null {
    if (!numbers || numbers.length === 0) return null;
    const counts = new Array<number>(DIST_LENGTH).fill(0);
    for (const n of numbers) {
        if (n >= 1 && n <= HLWY_MAX_DIGIT) counts[n - 1] += 1;
    }
    return counts.map((c) => c / numbers.length);
}

/** 355 桶整数计数（numberdist.Baseline.counts）；任一项不是非负整数就整条丢弃。 */
export function readDigitCounts(value: unknown): number[] | null {
    if (!Array.isArray(value) || value.length !== DIST_LENGTH) return null;
    const out: number[] = [];
    for (const item of value) {
        const n = intOrNull(item);
        if (n === null || n < 0) return null;
        out.push(n);
    }
    return out;
}

/** 由 355 桶计数换算占比；总数为 0（空基准）时返回 null，不拿 0 冒充分布。 */
export function distributionFromCounts(counts: number[] | null): number[] | null {
    if (!counts || counts.length !== DIST_LENGTH) return null;
    let total = 0;
    for (const c of counts) total += c;
    if (total <= 0) return null;
    return counts.map((c) => c / total);
}

/* ------------------------------------------------------------------ *
 * 主解析
 * ------------------------------------------------------------------ */

/**
 * 读报告里的基准快照。
 *
 * 快照就是 numberdist.Baseline 的**完整**对象：来源在 `source.kind`，原始数字在
 * `raw_numbers`，355 桶计数在 `counts`。这几样是离线换基准重算的唯一输入，所以
 * 不能用「只回 id/label/valid_count」的缩水副本顶替——那种副本一换基准就得回头
 * 找原文件，等于把证据换成了索引。
 *
 * 因此这里只认完整形状：`source.kind` 缺失就按「来源未标注」显示，不退回扁平
 * `source_kind`；有效数由 `raw_numbers` 数出来（Baseline 不另存派生值），分布由
 * 数字/计数现算。缺哪样就少哪样，不补默认值。
 */
