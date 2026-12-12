/** 凭据脱敏实证页的纯函数：分布归一、上下文高亮、结果文案键、筛选开关、移动端阈值。
 *  本文件被 web/tests/redact-telemetry.test.cjs 直接加载，只许相对路径导入。 */
import { DETECTORS } from './flags';

/** 实证片段留存档位：0 = 只记统计不存原文片段（后端 0..90）。 */
export const REDACT_RETENTION_OPTIONS = [0, 3, 7, 14, 30] as const;

/** 后端默认 7 天；设置串缺失/非法时才回退到这个值。 */
export const DEFAULT_REDACT_KEEP_DAYS = 7;

/** 只校验后端 0..90 的范围：服务端真值（例如 10）必须原样保留，不能折成档位。 */
export function validRedactKeepDays(value: number, fallback: number = DEFAULT_REDACT_KEEP_DAYS): number {
    return Number.isInteger(value) && value >= 0 && value <= 90 ? value : fallback;
}

/** 留存分段 = 五档 ∪ 服务端当前值，按天数升序；非标准值也要能显示并被选中。 */
export function redactKeepDayChoices(keepDays: number): number[] {
    const choices = new Set<number>([...REDACT_RETENTION_OPTIONS]);
    if (Number.isInteger(keepDays) && keepDays >= 0 && keepDays <= 90) choices.add(keepDays);
    return [...choices].sort((a, b) => a - b);
}

/** 与 useIsMobile / Tailwind md 同一条线：宽度 <= 767 走手机布局（底部抽屉）。 */
export const REDACT_MOBILE_MAX_WIDTH = 767;

export function isRedactMobileWidth(width: number): boolean {
    return Number.isFinite(width) && width <= REDACT_MOBILE_MAX_WIDTH;
}

export interface DetectorHitInput {
    detector: string;
    hits: number;
}

export interface DetectorDistributionEntry {
    letter: string;
    hits: number;
    /** 0..1；总命中为 0 时一律 0，不拿 0/0 冒充有占比。 */
    share: number;
}

/**
 * 把后端给的检测器命中数组归一到 HPSIBEGM 八项：缺项补零、未知字母忽略、
 * 重复字母累加、负数/非数字丢弃；占比按八项总和算，不受后端顺序影响。
 */
export function normalizeDetectorDistribution(detectors: readonly DetectorHitInput[] | undefined): DetectorDistributionEntry[] {
    const hitsByLetter = new Map<string, number>();
    for (const item of detectors ?? []) {
        const letter = String(item?.detector ?? '').trim().toUpperCase();
        const hits = Number(item?.hits);
        if (!letter || !Number.isFinite(hits) || hits < 0) continue;
        hitsByLetter.set(letter, (hitsByLetter.get(letter) ?? 0) + hits);
    }
    const total = DETECTORS.reduce((sum, { letter }) => sum + (hitsByLetter.get(letter) ?? 0), 0);
    return DETECTORS.map(({ letter }) => {
        const hits = hitsByLetter.get(letter) ?? 0;
        return { letter, hits, share: total > 0 ? hits / total : 0 };
    });
}

export interface ContextSegment {
    text: string;
    /** true = 这一段就是发往上游的占位符，渲染时高亮。 */
    hit: boolean;
}

/**
 * 按占位符切片上下文：空上下文 / 空占位符 / 没出现都退化成单个未命中片段，
 * 多次出现则逐段切开，绝不把占位符原文当普通文本吞掉。
 */
export function splitHighlightedContext(context: string, placeholder: string): ContextSegment[] {
    const text = context ?? '';
    const needle = placeholder ?? '';
    if (!needle || !text) return [{ text, hit: false }];
    const segments: ContextSegment[] = [];
    let cursor = 0;
    for (;;) {
        const at = text.indexOf(needle, cursor);
        if (at < 0) break;
        if (at > cursor) segments.push({ text: text.slice(cursor, at), hit: false });
        segments.push({ text: needle, hit: true });
        cursor = at + needle.length;
    }
    if (segments.length === 0) return [{ text, hit: false }];
    if (cursor < text.length) segments.push({ text: text.slice(cursor), hit: false });
    return segments;
}

/** 结果 → 三语文案键；未知结果按「无命中」处理（旧记录缺字段也不炸 UI）。 */
export function redactOutcomeKey(outcome: string): string {
    switch (outcome) {
        case 'redacted': return 'events.outcome.redacted';
        case 'restored': return 'events.outcome.restored';
        case 'failed': return 'events.outcome.failed';
        default: return 'events.outcome.clean';
    }
}

/** 点同一个检测器再点一次 = 取消过滤；大小写/空白先归一。 */
export function toggleDetectorFilter(current: string | undefined, letter: string): string | undefined {
    const normalized = String(letter ?? '').trim().toUpperCase();
    if (!normalized) return current;
    return current === normalized ? undefined : normalized;
}

/**
 * 合并无限分页的事件页（新→旧）：保持页序、按 id 去重。
 * 游标分页在并发写入时可能返回重叠行，重复的 id 绝不能在列表里出现两次。
 */
export function mergeRedactEventPages<T extends { id: number }>(pages: ReadonlyArray<ReadonlyArray<T>>): T[] {
    const seen = new Set<number>();
    const merged: T[] = [];
    for (const page of pages) {
        for (const item of page) {
            if (seen.has(item.id)) continue;
            seen.add(item.id);
            merged.push(item);
        }
    }
    return merged;
}
