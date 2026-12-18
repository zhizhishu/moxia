type Dict = Record<string, unknown>;
const record = (v: unknown): v is Dict => !!v && typeof v === 'object' && !Array.isArray(v);
const finite = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const count = (v: unknown): v is number => finite(v) && Number.isSafeInteger(v) && v >= 0;
const rate = (v: unknown): v is number => finite(v) && v >= 0 && v <= 1;
const str = (v: unknown) => typeof v === 'string' ? v : '';
export const isDriftReport = (v: unknown) => record(v) && v.schema === 'moxia-drift-report-v1';
export const driftPercent = (v: number) => (v * 100).toFixed(1) + '%';

export function baselineIdFor(candidate: number | null | undefined, text: string): number | null {
    if (!count(candidate) || !candidate || !/^[1-9]\d*$/.test(text.trim())) return null;
    const id = Number(text.trim());
    return Number.isSafeInteger(id) && id !== candidate ? id : null;
}

export function driftLogprobs(wanted: boolean, value: unknown) {
    const metrics = record(value) ? value : {};
    const status = wanted ? str(metrics.status) || 'not_returned' : 'off';
    const captured = wanted && (status === 'captured' || status === 'partial') &&
        count(metrics.captured) && metrics.captured > 0;
    return {
        status,
        captured: captured && count(metrics.captured) ? metrics.captured : 0,
        top1: captured && rate(metrics.mean_top1_prob) ? metrics.mean_top1_prob : null,
        entropy: captured && finite(metrics.mean_coarse_entropy) && metrics.mean_coarse_entropy >= 0
            ? metrics.mean_coarse_entropy : null,
    };
}

function readCategory(value: unknown) {
    if (!record(value) || !str(value.category) || !count(value.total) || !count(value.passed) ||
        value.passed > value.total) return null;
    return { name: str(value.category), passed: value.passed, total: value.total };
}

function readItem(value: unknown) {
    if (!record(value) || !str(value.question_id) || !count(value.repeat) ||
        ['passed', 'invalid', 'failed', 'truncated'].some(k => typeof value[k] !== 'boolean')) return null;
    return {
        id: str(value.question_id), repeat: value.repeat, category: str(value.category),
        passed: value.passed === true, invalid: value.invalid === true, failed: value.failed === true,
        truncated: value.truncated === true, reason: str(value.reason), excerpt: str(value.excerpt),
        latency: count(value.latency_ms) ? value.latency_ms : null, finish: str(value.finish_reason),
        metrics: record(value.logprobs) ? value.logprobs : null,
    };
}

// Fail closed on damaged history. A missing denominator, item or rate is not a passing run.
export function readDriftReport(raw: unknown) {
    if (!record(raw) || !isDriftReport(raw) || !record(raw.summary)) return null;
    const s = raw.summary;
    if (typeof raw.want_logprobs !== 'boolean' || (raw.repeats !== 1 && raw.repeats !== 2) ||
        !str(raw.suite_id) || !str(raw.suite_sha256) || !count(raw.planned_calls) ||
        !count(raw.started_calls) || raw.started_calls > raw.planned_calls ||
        !count(s.total) || !count(s.passed) || !count(s.invalid) || !count(s.failed) || !count(s.truncated) ||
        [s.passed, s.invalid, s.failed, s.truncated].some(n => n > Number(s.total)) ||
        !rate(s.pass_rate) || !rate(s.ci95_low) || !rate(s.ci95_high) || s.ci95_low > s.ci95_high) return null;
    const entries = raw.items === null && s.total === 0 ? [] : raw.items;
    const cats = s.categories === null && s.total === 0 ? [] : s.categories;
    if (!Array.isArray(entries) || !Array.isArray(cats) || entries.length !== s.total) return null;
    const items = entries.map(readItem);
    const categories = cats.map(readCategory);
    if (items.some(i => i === null) || categories.some(c => c === null)) return null;
    return {
        suite: str(raw.suite_id), hash: str(raw.suite_sha256), repeats: raw.repeats, wanted: raw.want_logprobs,
        requested: str(raw.requested_model), upstream: str(raw.upstream_model), channel: str(raw.channel_name),
        execution: str(raw.execution), planned: raw.planned_calls, started: raw.started_calls,
        passed: s.passed, total: s.total, invalid: s.invalid, failed: s.failed, truncated: s.truncated,
        passRate: s.pass_rate, low: s.ci95_low, high: s.ci95_high,
        categories: categories.filter((c): c is NonNullable<typeof c> => c !== null),
        items: items.filter((i): i is NonNullable<typeof i> => i !== null),
        log: driftLogprobs(raw.want_logprobs, {
            ...s, status: s.logprobs_status, captured: s.logprobs_captured_items,
        }),
    };
}
