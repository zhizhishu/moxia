import type { RequestAuditRule } from '@/api/endpoints/request-audit';

export type RuleTargets = NonNullable<RequestAuditRule['targets']>;
export const targetKinds = ['user_ids', 'plan_ids', 'channel_ids'] as const;
export type TargetKind = (typeof targetKinds)[number];

export function positiveTargetID(id: number): boolean {
    return Number.isSafeInteger(id) && id > 0;
}

/** Store only nonempty dimensions. Never reinterpret an empty targeted draft as public. */
export function setTargetID(targets: RuleTargets, kind: TargetKind, id: number, add: boolean): RuleTargets {
    if (!positiveTargetID(id)) return targets;
    const next = { ...targets };
    const ids = new Set(targets[kind] ?? []);
    if (add) ids.add(id);
    else ids.delete(id);
    if (ids.size) next[kind] = [...ids].sort((a, b) => a - b);
    else delete next[kind];
    return next;
}

export function hasValidTargets(targets: RuleTargets): boolean {
    const dimensions = targetKinds.map((kind) => targets[kind]).filter((ids) => ids !== undefined);
    return dimensions.length > 0 && dimensions.every((ids) => Array.isArray(ids) && ids.length > 0 && ids.every(positiveTargetID));
}

export function targetedReview(rule: RequestAuditRule): boolean {
    return rule.targets !== undefined && !!rule.instructions.trim();
}

export function usesErrorPolicy(rule: RequestAuditRule): boolean {
    return targetedReview(rule) && rule.action === 'block';
}

export function ruleWithScope(rule: RequestAuditRule, targeted: boolean, targets: RuleTargets): RequestAuditRule | null {
    const next = { ...rule };
    // A form selection of Default writes an own undefined on_error. Keep that
    // deletion signal through the dialog and queued merge; the wire codec omits it.
    if (!targeted) {
        if (rule.targets !== undefined) next.targets = undefined;
        return next;
    }
    if (!hasValidTargets(targets)) return null;
    next.targets = targets;
    if (targetedReview(next)) next.always_review = true;
    return next;
}
