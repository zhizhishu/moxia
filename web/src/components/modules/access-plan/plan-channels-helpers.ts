/**
 * Pure member-channel logic for the plan member dialog: no React, no fetch, no state.
 * Every sentence the user sees comes from text.ts via accessPlanText.
 */
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import type { ChannelModelMapping, RouteChannelModel } from './types';

export type PlanChannelOption = { id: number; name: string; enabled?: boolean };

/** Model names a dialog row prints before the rest collapses into a "+N" pill. */
export const CHANNEL_MODEL_SAMPLE = 3;

export type PlanChannelSelection = {
    explicitMemberIds: Set<number>;
    activeTargetChannelIds: Set<number>;
    isLegacyEmptyMembers: boolean;
    initialSelectedIds: Set<number>;
    unassignedEnabledChannels: PlanChannelOption[];
};

/**
 * Which channels the dialog opens with. A plan that never stored an explicit member set
 * (`member_channel_ids` empty) but already has routes on the canvas is preselected from
 * those routes: nothing changes visually, and the first save turns that guess into the
 * explicit set that the server-side sync follows from then on.
 */
export function derivePlanChannelSelection(
    plan: AccessPlan,
    channels: ReadonlyArray<PlanChannelOption>,
): PlanChannelSelection {
    const explicitMemberIds = new Set(plan.member_channel_ids ?? []);
    const activeTargetChannelIds = new Set((plan.route_targets ?? []).map((target) => target.channel_id));
    const isLegacyEmptyMembers = explicitMemberIds.size === 0 && activeTargetChannelIds.size > 0;
    const initialSelectedIds = new Set(isLegacyEmptyMembers ? activeTargetChannelIds : explicitMemberIds);
    const unassignedEnabledChannels = channels.filter((channel) => (
        channel.enabled !== false && !initialSelectedIds.has(channel.id)
    ));
    return { explicitMemberIds, activeTargetChannelIds, isLegacyEmptyMembers, initialSelectedIds, unassignedEnabledChannels };
}

/** Enabled channels only: the amber "not joined yet" counter must never nag about a disabled one. */
export function enabledChannelIds(channels: ReadonlyArray<PlanChannelOption>): number[] {
    return channels.filter((channel) => channel.enabled !== false).map((channel) => channel.id);
}

/**
 * Every name a client can call on this channel: the directly served models plus the
 * mapping aliases (the `from` side is what a request may ask for). Case-insensitive
 * dedup on the trimmed name, sorted so the sample stays stable between renders.
 */
export function collectChannelModelNames(
    channelModels: ReadonlyArray<RouteChannelModel>,
    channelMappings: ReadonlyArray<ChannelModelMapping>,
): Map<number, string[]> {
    const buckets = new Map<number, Map<string, string>>();
    const bucketOf = (channelId: number) => {
        if (!buckets.has(channelId)) buckets.set(channelId, new Map<string, string>());
        return buckets.get(channelId) as Map<string, string>;
    };
    // First spelling wins: a directly served model keeps its own name when an alias only
    // differs by case ("ALPHA-ONE" must not rename the model the channel really serves).
    const keepName = (bucket: Map<string, string>, name: string) => {
        const key = name.toLowerCase();
        if (!bucket.has(key)) bucket.set(key, name);
    };
    channelModels.forEach((model) => {
        const name = cleanOneMillionModelName(model.name);
        if (name && model.enabled !== false) keepName(bucketOf(model.channel_id), name);
    });
    channelMappings.forEach((mapping) => {
        const alias = cleanOneMillionModelName(mapping.fromModel);
        if (alias) keepName(bucketOf(mapping.channelId), alias);
    });
    const out = new Map<number, string[]>();
    buckets.forEach((bucket, channelId) => {
        out.set(channelId, [...bucket.values()].sort((a, b) => a.localeCompare(b)));
    });
    return out;
}

/**
 * Row summary: how many models the channel serves and the first three names.
 * `index` is the optional precomputed output of collectChannelModelNames, so a whole
 * dialog list is summarised in one pass instead of one pass per row.
 */
export function summarizeChannelModels(
    channelId: number,
    channelModels: ReadonlyArray<RouteChannelModel>,
    channelMappings: ReadonlyArray<ChannelModelMapping>,
    index?: Map<number, string[]>,
): { count: number; names: string[] } {
    const all = (index ?? collectChannelModelNames(channelModels, channelMappings)).get(channelId) ?? [];
    return { count: all.length, names: all.slice(0, CHANNEL_MODEL_SAMPLE) };
}

export type PlanChannelRow = {
    id: number;
    name: string;
    enabled: boolean;
    selected: boolean;
    modelCount: number;
    modelNames: string[];
};

/** 0 = enabled and not joined yet (what the counter is about), 1 = joined, 2 = disabled. */
export function channelMembershipRank(channel: PlanChannelOption, selectedIds: ReadonlySet<number>): 0 | 1 | 2 {
    if (channel.enabled === false) return 2;
    return selectedIds.has(channel.id) ? 1 : 0;
}

/** Name, "#ID" and any model the channel serves — the search box finds all three. */
export function matchesChannelQuery(row: PlanChannelRow, modelNames: ReadonlyArray<string>, query: string): boolean {
    if (!query) return true;
    if (row.name.toLowerCase().includes(query)) return true;
    const idText = String(row.id);
    if (query.startsWith('#') ? query.slice(1) === idText : idText.includes(query)) return true;
    return modelNames.some((model) => model.toLowerCase().includes(query));
}

export type PlanChannelRowsArgs = {
    channels: ReadonlyArray<PlanChannelOption>;
    selectedIds: ReadonlySet<number>;
    channelModels: ReadonlyArray<RouteChannelModel>;
    channelMappings: ReadonlyArray<ChannelModelMapping>;
    query?: string;
};

/** Rows in display order: enabled+unjoined first, then enabled+joined, disabled last. */
export function buildPlanChannelRows(args: PlanChannelRowsArgs): PlanChannelRow[] {
    const index = collectChannelModelNames(args.channelModels, args.channelMappings);
    const query = (args.query ?? '').trim().toLowerCase();
    return args.channels
        .map((channel) => {
            const summary = summarizeChannelModels(channel.id, args.channelModels, args.channelMappings, index);
            const row: PlanChannelRow = {
                id: channel.id,
                name: channel.name,
                enabled: channel.enabled !== false,
                selected: args.selectedIds.has(channel.id),
                modelCount: summary.count,
                modelNames: summary.names,
            };
            return { row, modelNames: index.get(channel.id) ?? [] };
        })
        .filter((entry) => matchesChannelQuery(entry.row, entry.modelNames, query))
        .sort((a, b) => (
            channelMembershipRank(a.row, args.selectedIds) - channelMembershipRank(b.row, args.selectedIds)
            || a.row.name.localeCompare(b.row.name)
            || a.row.id - b.row.id
        ))
        .map((entry) => entry.row);
}

/** Select-all touches enabled channels only; a joined-but-disabled channel keeps its seat. */
export function toggleAllEnabledChannels(
    channels: ReadonlyArray<PlanChannelOption>,
    selectedIds: ReadonlySet<number>,
    checked: boolean,
): Set<number> {
    const next = new Set(selectedIds);
    enabledChannelIds(channels).forEach((id) => {
        if (checked) next.add(id);
        else next.delete(id);
    });
    return next;
}

/** The payload set: unique positive ids in ascending order (the server rebuilds the table). */
export function sortedMemberChannelIds(selectedIds: ReadonlySet<number>): number[] {
    return [...selectedIds].filter((id) => Number.isSafeInteger(id) && id > 0).sort((a, b) => a - b);
}
