import type { HlwyCounts } from '@/api/endpoints/model-audit';
import { DIST_LENGTH, HLWY_MAX_DIGIT, type HlwyStatView, type HlwyQualityView } from './hlwy-types';
export function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

export function numOrNull(value: unknown): number | null {
    return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

export function intOrNull(value: unknown): number | null {
    const n = numOrNull(value);
    return n !== null && Number.isInteger(n) ? n : null;
}

export function strOrEmpty(value: unknown): string {
    return typeof value === 'string' ? value : '';
}

export function boolOrNull(value: unknown): boolean | null {
    return typeof value === 'boolean' ? value : null;
}

export function strArray(value: unknown): string[] {
    if (!Array.isArray(value)) return [];
    return value.filter((item): item is string => typeof item === 'string');
}

/** 355 项、有限、非负的分布数组；否则 null（不截断、不补齐）。 */
export function readDistribution(value: unknown): number[] | null {
    if (!Array.isArray(value) || value.length !== DIST_LENGTH) return null;
    const out: number[] = [];
    for (const item of value) {
        const n = numOrNull(item);
        if (n === null || n < 0) return null;
        out.push(n);
    }
    return out;
}

/** 1..355 的整数样本序列；任一项越界就整条丢弃（不静默过滤）。 */
export function readNumbers(value: unknown): number[] | null {
    if (!Array.isArray(value) || value.length === 0) return null;
    const out: number[] = [];
    for (const item of value) {
        const n = intOrNull(item);
        if (n === null || n < 1 || n > HLWY_MAX_DIGIT) return null;
        out.push(n);
    }
    return out;
}

export function readCounts(value: unknown): HlwyCounts | null {
    if (!isRecord(value)) return null;
    const plannedCalls = intOrNull(value.planned_calls);
    const startedSlots = intOrNull(value.started_slots);
    const valid = intOrNull(value.valid);
    const invalid = intOrNull(value.invalid);
    const failed = intOrNull(value.failed);
    const unresolved = intOrNull(value.unresolved);
    if (
        plannedCalls === null ||
        startedSlots === null ||
        valid === null ||
        invalid === null ||
        failed === null ||
        unresolved === null
    ) {
        return null;
    }
    return {
        planned_calls: plannedCalls,
        started_slots: startedSlots,
        valid,
        invalid,
        failed,
        unresolved,
    };
}

export function readStats(value: unknown): HlwyStatView | null {
    if (!isRecord(value)) return null;
    return {
        mean: numOrNull(value.mean),
        stdDev: numOrNull(value.std_dev),
        median: numOrNull(value.median),
        min: numOrNull(value.min),
        max: numOrNull(value.max),
        mode: numOrNull(value.mode),
        modeCount: numOrNull(value.mode_count),
        unique: numOrNull(value.unique),
    };
}

export function readQuality(value: unknown): HlwyQualityView | null {
    if (!isRecord(value)) return null;
    return {
        strictInteger: intOrNull(value.strict_integer),
        permissive: intOrNull(value.permissive),
        truncated: intOrNull(value.truncated),
    };
}

/* ------------------------------------------------------------------ *
 * 文案映射（全部中性：只说条件与分布，不说真假）
 * ------------------------------------------------------------------ */
