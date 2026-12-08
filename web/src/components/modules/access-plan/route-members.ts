import type { AccessPlanRouteTarget } from '@/api/endpoints/access-plan';

/** Channel facts the plan page already receives for the route canvas. */
export type RouteChannelState = { id: number; enabled?: boolean };

/**
 * Disabled channels that actually have a row in this draft.
 *
 * Deliberately derived from the draft rows, not from `member_channel_ids`: an empty/legacy
 * member list must never mean "every disabled channel is a member". A disabled channel with
 * no draft row is not sent and gains no membership.
 */
export function disabledRouteTargetChannelIds(
    targets: readonly AccessPlanRouteTarget[],
    channels: readonly RouteChannelState[],
): Set<number> {
    const disabled = new Set(
        channels.filter((channel) => channel.enabled === false).map((channel) => channel.id),
    );
    const present = new Set<number>();
    targets.forEach((target) => {
        if (disabled.has(target.channel_id)) present.add(target.channel_id);
    });
    return present;
}

/**
 * Split draft rows for the full-table save.
 *
 * Disabled-channel rows are raw pass-through: the backend rebuilds every rule from the
 * submitted targets, so dropping these rows deletes disabled-only request models (and their
 * mode / billing / fallback config). They must be present in the payload with their original
 * values. Enabled-channel rows are the editable set and keep the existing normalization.
 */
export function splitRouteTargetsByChannel(
    targets: readonly AccessPlanRouteTarget[],
    disabledChannelIds: ReadonlySet<number>,
): { normalized: AccessPlanRouteTarget[]; raw: AccessPlanRouteTarget[] } {
    const normalized: AccessPlanRouteTarget[] = [];
    const raw: AccessPlanRouteTarget[] = [];
    targets.forEach((target) => {
        if (disabledChannelIds.has(target.channel_id)) raw.push(target);
        else normalized.push(target);
    });
    return { normalized, raw };
}
