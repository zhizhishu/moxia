import type { RequestAuditRecord, RequestAuditRule } from '@/api/endpoints/request-audit';
import { recordMethod } from './record-view';

// Only these stages use request rules. Reply rules and moderation categories have separate IDs.
export function currentRuleHits(
    record: Pick<RequestAuditRecord, 'method' | 'policy_event' | 'rules_hit'>,
    rules: readonly RequestAuditRule[],
) {
    const method = recordMethod(record);
    if (method !== 'decisions' && method !== 'local') return [];
    const ids = new Set(record.rules_hit?.split(',').map((id) => id.trim()).filter(Boolean));
    return Array.from(ids, (id) => ({ id, rule: rules.find((rule) => rule.id.trim() === id) }));
}

export type TrialInputs = { allow: string; block: string; original: string; candidate: string };

function unit(value: string) {
    const raw = value.trim();
    if (!/^(?:\d+(?:\.\d*)?|\.\d+)$/.test(raw)) return null;
    const n = Number(raw);
    return n >= 0 && n <= 1 ? n : null;
}

// Reuse the exact same two manually supplied scores for both cutoffs. A tie is a hit.
export function compareThresholds(input: TrialInputs) {
    const allow = unit(input.allow);
    const block = unit(input.block);
    const original = unit(input.original);
    const candidate = unit(input.candidate);
    if (allow === null || block === null || !original || !candidate) return null;
    const count = (threshold: number) => ({
        threshold,
        falsePositive: Number(allow >= threshold),
        falseNegative: Number(block < threshold),
    });
    return { original: count(original), candidate: count(candidate) };
}
