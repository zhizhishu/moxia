/**
 * Pure logic for the plan-route JSON editor (scheme 2A): no React, no fetch, no backend request.
 * Rule level: mode, fallback_mode, priority_overridden. Line level: priority, enabled, weight, billing.
 * Every sentence the user sees comes from text.ts via accessPlanText('routes.jsonIssue.<code>').
 */
import type { AccessPlanRouteTarget, BillingModelSource, RouteFallbackMode } from '@/api/endpoints/access-plan';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { clampRoutePriority, normalizeRouteMode, SPREAD_TIERED_MODE } from './helpers';
import { accessPlanText } from './text';

export type RouteEditorChannel = { id: number; name: string; enabled?: boolean };
export type RouteEditorChannelModel = { channel_id: number; name: string; enabled?: boolean };
export type RouteEditorMapping = { channelId: number; fromModel: string; toModel: string };
export type RouteDirectoryModel = { request_model: string; upstream_model: string };
export type RouteDirectoryChannel = { id: number; name: string; enabled: boolean; models: RouteDirectoryModel[] };

export type RouteJsonIssueCode =
    | 'syntax' | 'shape' | 'rowNotObject' | 'rowRequestModel' | 'rowUpstreamModel'
    | 'rowChannelId' | 'rowChannelMissing' | 'rowMode' | 'rowEnabled' | 'rowWeight'
    | 'rowPriority' | 'rowPriorityOverridden' | 'rowBillingSource' | 'rowBillingOverride'
    | 'rowFallbackMode' | 'rowDuplicate' | 'rowModeConflict' | 'rowFallbackConflict' | 'rowPriorityConflict'
    | 'rowUnsupported' | 'rowUpstreamMapped' | 'jsonEmpty';

/** `row` is the 1-based row number and only appears on row issues. */
export type RouteJsonIssue = { code: RouteJsonIssueCode; row?: number; field?: string; params?: Record<string, string | number> };
export type RouteJsonValidation = {
    /** Normalized rows; empty as soon as `errors` is not. */
    targets: AccessPlanRouteTarget[];
    errors: string[];
    warnings: string[];
    /** Stable codes alongside the localized strings, so the UI never parses prose. */
    issues: RouteJsonIssue[];
};
export type RouteReplacementSummary = { added: number; modified: number; removed: number; clearsAll: boolean };

export const BILLING_MODEL_SOURCES: readonly BillingModelSource[] = ['request_model', 'upstream_model', 'override_model'];
export const ROUTE_FALLBACK_MODES: readonly RouteFallbackMode[] = ['none', 'failover', 'return_group'];
export const ROUTE_MODES: readonly number[] = [1, 3, SPREAD_TIERED_MODE];
const WARNING_CODES: ReadonlySet<RouteJsonIssueCode> = new Set<RouteJsonIssueCode>(['jsonEmpty', 'rowUnsupported', 'rowUpstreamMapped']);
/** Fields that may be left out; anything supplied (null included) has to pass its own check. */
const OPTIONAL_CHECKS: ReadonlyArray<[string, RouteJsonIssueCode, (value: unknown) => boolean]> = [
    ['mode', 'rowMode', (v) => typeof v === 'number' && ROUTE_MODES.includes(v)],
    ['fallback_mode', 'rowFallbackMode', (v) => ROUTE_FALLBACK_MODES.includes(v as RouteFallbackMode)],
    ['enabled', 'rowEnabled', (v) => typeof v === 'boolean'],
    ['priority_overridden', 'rowPriorityOverridden', (v) => typeof v === 'boolean'],
    ['weight', 'rowWeight', (v) => typeof v === 'number' && Number.isFinite(v) && v > 0],
    ['priority', 'rowPriority', (v) => typeof v === 'number' && Number.isSafeInteger(v) && v >= 1],
    ['billing_model_source', 'rowBillingSource', (v) => BILLING_MODEL_SOURCES.includes(v as BillingModelSource)],
    ['billing_model_override', 'rowBillingOverride', (v) => typeof v === 'string'],
];

const issueText = (issue: RouteJsonIssue) => accessPlanText(`routes.jsonIssue.${issue.code}`, issue.params ?? {});
const requestKey = (model: unknown) => cleanOneMillionModelName(typeof model === 'string' ? model : '').toLowerCase();
const pairKey = (modelKey: string, channelId: number) => `${modelKey}|${channelId}`;
const absent = (value: unknown) => value === undefined;
const isPlainObject = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null && !Array.isArray(value);
const fallbackBucket = (mode: RouteFallbackMode | undefined): 'none' | 'return_group' => (mode === 'none' ? 'none' : 'return_group');

/** One rule as seen while validating or merging: one mode, fallback, override lock and rank set. */
type RouteRuleState = { mode: number; fallback: RouteFallbackMode; override?: boolean; ranks: Set<number> };

/** Effective values only, so `undefined` and an explicit default count as the same line to the summary. */
const canonical = (target: AccessPlanRouteTarget) => {
    const mode = normalizeRouteMode(target.mode);
    return [requestKey(target.request_model), target.channel_id, cleanOneMillionModelName(target.upstream_model).toLowerCase(),
        clampRoutePriority(target.priority), Number(target.weight ?? 1), target.enabled !== false,
        target.billing_model_source ?? 'request_model', cleanOneMillionModelName(target.billing_model_override ?? '').toLowerCase(),
        mode, target.priority_overridden ?? (mode !== 1), fallbackBucket(target.fallback_mode)].join('|');
};

/** Fill-first ranks stay unique inside a rule; tiers (6) and plain spread (1) are never renumbered. */
const nextRank = (mode: number, explicit: number, ranks: ReadonlySet<number>) => {
    if (mode === 1) return 1;
    if (mode === SPREAD_TIERED_MODE || !ranks.has(explicit)) return explicit;
    return Math.max(0, ...ranks) + 1;
};

/**
 * What each channel can serve. Disabled channels stay listed but never become candidates. A redirect
 * wins over the identity name and only counts when the raw admitted-model list serves its target.
 */
export function buildRouteDirectory(
    channels: ReadonlyArray<RouteEditorChannel>,
    channelModels: ReadonlyArray<RouteEditorChannelModel>,
    channelMappings: ReadonlyArray<RouteEditorMapping>,
): RouteDirectoryChannel[] {
    const served = new Map<number, Map<string, RouteDirectoryModel>>();
    const bucketOf = (channelId: number) => {
        if (!served.has(channelId)) served.set(channelId, new Map<string, RouteDirectoryModel>());
        return served.get(channelId) as Map<string, RouteDirectoryModel>;
    };
    channelModels.forEach((model) => {
        const name = cleanOneMillionModelName(model.name);
        if (name && model.enabled !== false) bucketOf(model.channel_id).set(name.toLowerCase(), { request_model: name, upstream_model: name });
    });
    const redirects = new Map<number, Map<string, RouteDirectoryModel>>();
    channelMappings.forEach((mapping) => {
        const from = cleanOneMillionModelName(mapping.fromModel);
        const to = served.get(mapping.channelId)?.get(cleanOneMillionModelName(mapping.toModel).toLowerCase());
        if (!from || !to) return;
        const bucket = redirects.get(mapping.channelId) ?? new Map<string, RouteDirectoryModel>();
        bucket.set(from.toLowerCase(), { request_model: from, upstream_model: to.upstream_model });
        redirects.set(mapping.channelId, bucket);
    });
    return [...channels]
        .sort((a, b) => a.id - b.id)
        .map((channel) => {
            const models = new Map<string, RouteDirectoryModel>(served.get(channel.id));
            redirects.get(channel.id)?.forEach((model, key) => models.set(key, model));
            return {
                id: channel.id,
                name: channel.name,
                enabled: channel.enabled !== false,
                models: [...models.values()].map((model) => ({ ...model })).sort((a, b) => a.request_model.localeCompare(b.request_model)),
            };
        });
}

/** Still-addable lines: enabled channels only, and never a (request model, channel) pair that exists. */
export function scanRouteCandidates(
    directory: ReadonlyArray<RouteDirectoryChannel>,
    targets: ReadonlyArray<AccessPlanRouteTarget>,
): AccessPlanRouteTarget[] {
    const taken = new Set(targets.map((target) => pairKey(requestKey(target.request_model), target.channel_id)));
    const candidates: AccessPlanRouteTarget[] = [];
    directory.forEach((channel) => {
        if (channel.enabled === false) return;
        channel.models.forEach((model) => {
            if (taken.has(pairKey(requestKey(model.request_model), channel.id))) return;
            // Neutral line: mergeRouteCandidates resolves mode / fallback / override lock from the rule.
            candidates.push({
                request_model: model.request_model, channel_id: channel.id, upstream_model: model.upstream_model,
                priority: 1, weight: 1, enabled: true, billing_model_source: 'request_model',
            });
        });
    });
    return candidates;
}

/** The real, complete route config as JSON (no metadata, no prompt echo), priority and
 * priority_overridden as stored: "fill in the current config" round-trips unchanged. */
export function serializeRouteTargets(targets: ReadonlyArray<AccessPlanRouteTarget>): string {
    const rows = targets.map((target) => {
        const mode = normalizeRouteMode(target.mode);
        const billingSource = target.billing_model_source ?? 'request_model';
        const billingOverride = cleanOneMillionModelName(target.billing_model_override ?? '');
        const row: Record<string, unknown> = {
            request_model: cleanOneMillionModelName(target.request_model), channel_id: target.channel_id,
            upstream_model: cleanOneMillionModelName(target.upstream_model),
            priority: clampRoutePriority(target.priority),
            weight: Number(target.weight ?? 1), enabled: target.enabled !== false,
            billing_model_source: billingSource, mode,
            priority_overridden: target.priority_overridden ?? (mode !== 1),
            fallback_mode: target.fallback_mode ?? 'return_group',
        };
        // A blank override is noise: it only means something for override_model (and is validated there).
        if (billingOverride || billingSource === 'override_model') row.billing_model_override = billingOverride;
        return row;
    });
    return JSON.stringify(rows, null, 2);
}

/** Validate a pasted config (bare array or { targets }) against the live channel list: errors block,
 * warnings do not, absent rule-level fields stay absent and supplied ones are kept verbatim. */
export function validateRouteJSON(
    jsonText: string,
    channels: ReadonlyArray<RouteEditorChannel>,
    directory: ReadonlyArray<RouteDirectoryChannel>,
    ready = true,
): RouteJsonValidation {
    const issues: RouteJsonIssue[] = [];
    const add = (code: RouteJsonIssueCode, row?: number, field?: string, extra?: Record<string, string | number>) => {
        issues.push({ code, row, field, params: row === undefined ? extra : { row, ...extra } });
    };
    const finish = (targets: AccessPlanRouteTarget[]): RouteJsonValidation => {
        const errors = issues.filter((issue) => !WARNING_CODES.has(issue.code)).map(issueText);
        const warnings = issues.filter((issue) => WARNING_CODES.has(issue.code)).map(issueText);
        return { targets: errors.length > 0 ? [] : targets, errors, warnings, issues };
    };

    let parsed: unknown;
    try { parsed = JSON.parse(jsonText); } catch { add('syntax'); return finish([]); }
    const rawRows: unknown[] | null = Array.isArray(parsed)
        ? parsed
        : isPlainObject(parsed) && Array.isArray(parsed.targets) ? parsed.targets : null;
    if (!rawRows) { add('shape'); return finish([]); }
    if (rawRows.length === 0) add('jsonEmpty');

    const known = new Set(channels.map((channel) => channel.id));
    const support = new Map<number, Map<string, string>>();
    directory.forEach((entry) => support.set(entry.id, new Map(entry.models.map((model) => [
        requestKey(model.request_model), cleanOneMillionModelName(model.upstream_model).toLowerCase(),
    ] as [string, string]))));

    const seen = new Map<string, number>();
    const ruleMode = new Map<string, { value: number; row: number }>();
    const ruleFallback = new Map<string, { value: RouteFallbackMode; row: number }>();
    const ruleOverride = new Map<string, { value: boolean; row: number }>();
    const ruleCount = new Map<string, number>();
    const rows: AccessPlanRouteTarget[] = [];

    rawRows.forEach((raw, index) => {
        const row = index + 1;
        if (!isPlainObject(raw)) { add('rowNotObject', row); return; }
        const request = typeof raw.request_model === 'string' ? cleanOneMillionModelName(raw.request_model) : '';
        const upstream = typeof raw.upstream_model === 'string' ? cleanOneMillionModelName(raw.upstream_model) : '';
        if (!request) { add('rowRequestModel', row, 'request_model'); return; }
        if (!upstream) { add('rowUpstreamModel', row, 'upstream_model'); return; }
        const channelId = typeof raw.channel_id === 'number' && Number.isSafeInteger(raw.channel_id) ? raw.channel_id : 0;
        if (channelId < 1) { add('rowChannelId', row, 'channel_id'); return; }
        if (!known.has(channelId)) { add('rowChannelMissing', row, 'channel_id', { channel: channelId }); return; }
        const modelKey = requestKey(request);
        const key = pairKey(modelKey, channelId);
        const first = seen.get(key);
        if (first !== undefined) { add('rowDuplicate', row, undefined, { first, second: row, channel: channelId, model: request }); return; }
        seen.set(key, row);
        const broken = OPTIONAL_CHECKS.find(([field, , ok]) => !absent(raw[field]) && !ok(raw[field]));
        if (broken) { add(broken[1], row, broken[0]); return; }

        const mode = absent(raw.mode) ? undefined : normalizeRouteMode(raw.mode as number);
        const fallback = absent(raw.fallback_mode) ? undefined : raw.fallback_mode as RouteFallbackMode;
        const lock = absent(raw.priority_overridden) ? undefined : raw.priority_overridden as boolean;
        const billingSource = absent(raw.billing_model_source) ? undefined : raw.billing_model_source as BillingModelSource;
        const billingOverride = typeof raw.billing_model_override === 'string' ? cleanOneMillionModelName(raw.billing_model_override) : '';
        if (billingSource === 'override_model' && !billingOverride) { add('rowBillingOverride', row, 'billing_model_override'); return; }

        // mode / fallback_mode / priority_overridden are rule level: one value per request model.
        const modeSeen = ruleMode.get(modelKey);
        if (mode !== undefined && !modeSeen) ruleMode.set(modelKey, { value: mode, row });
        else if (mode !== undefined && modeSeen && modeSeen.value !== mode) {
            add('rowModeConflict', row, 'mode', { model: request, first: modeSeen.row, second: row, firstValue: modeSeen.value, secondValue: mode });
        }
        const fallbackSeen = ruleFallback.get(modelKey);
        if (fallback !== undefined && !fallbackSeen) ruleFallback.set(modelKey, { value: fallback, row });
        else if (fallback !== undefined && fallbackSeen && fallbackBucket(fallbackSeen.value) !== fallbackBucket(fallback)) {
            add('rowFallbackConflict', row, 'fallback_mode', { model: request, first: fallbackSeen.row, second: row });
        }
        const lockSeen = ruleOverride.get(modelKey);
        if (lock !== undefined && !lockSeen) ruleOverride.set(modelKey, { value: lock, row });
        else if (lock !== undefined && lockSeen && lockSeen.value !== lock) {
            add('rowPriorityConflict', row, 'priority_overridden', { model: request, first: lockSeen.row, second: row });
        }

        // Support is a hint, not a law: the channel model list may simply be stale.
        if (ready) {
            const expected = support.get(channelId)?.get(modelKey);
            if (!expected) add('rowUnsupported', row, 'upstream_model', { channel: channelId, upstream });
            else if (expected !== upstream.toLowerCase()) add('rowUpstreamMapped', row, 'upstream_model', { channel: channelId, request, mapped: expected, upstream });
        }

        const seq = (ruleCount.get(modelKey) ?? 0) + 1;
        ruleCount.set(modelKey, seq);
        const entry: AccessPlanRouteTarget = {
            request_model: request, channel_id: channelId, upstream_model: upstream,
            priority: absent(raw.priority) ? seq : raw.priority as number,
            weight: absent(raw.weight) ? 1 : raw.weight as number,
            enabled: absent(raw.enabled) ? true : raw.enabled === true,
        };
        if (billingSource) entry.billing_model_source = billingSource;
        if (billingOverride) entry.billing_model_override = billingOverride;
        if (mode !== undefined) entry.mode = mode;
        if (fallback !== undefined) entry.fallback_mode = fallback;
        if (lock !== undefined) entry.priority_overridden = lock;
        rows.push(entry);
    });

    // Fill in only what the JSON left out; anything it stated is kept verbatim.
    const targets = rows.map((row) => {
        const modelKey = requestKey(row.request_model);
        const mode = row.mode ?? ruleMode.get(modelKey)?.value;
        const fallback = row.fallback_mode ?? ruleFallback.get(modelKey)?.value;
        const lock = row.priority_overridden ?? ruleOverride.get(modelKey)?.value ?? (mode === undefined ? undefined : mode !== 1);
        const next: AccessPlanRouteTarget = { ...row };
        if (mode === undefined) delete next.mode; else next.mode = mode;
        if (fallback === undefined) delete next.fallback_mode; else next.fallback_mode = fallback;
        if (lock === undefined) delete next.priority_overridden; else next.priority_overridden = lock;
        return next;
    });
    return finish(targets);
}

/** Counts only. Server metadata, the prompt echo and a reordering change nothing; clearsAll is true
 * for an empty `next` even when `current` is already empty. */
export function routeReplacementSummary(
    current: ReadonlyArray<AccessPlanRouteTarget>,
    next: ReadonlyArray<AccessPlanRouteTarget>,
): RouteReplacementSummary {
    const before = new Map<string, string>();
    current.forEach((target) => before.set(pairKey(requestKey(target.request_model), target.channel_id), canonical(target)));
    const kept = new Set<string>();
    let added = 0;
    let modified = 0;
    next.forEach((target) => {
        const key = pairKey(requestKey(target.request_model), target.channel_id);
        kept.add(key);
        const previous = before.get(key);
        if (previous === undefined) added += 1;
        else if (previous !== canonical(target)) modified += 1;
    });
    const removed = [...before.keys()].filter((key) => !kept.has(key)).length;
    return { added, modified, removed, clearsAll: next.length === 0 };
}

/**
 * Append-only merge for the candidate picker and the JSON import: every line already on the plan is
 * returned untouched and only unrouted pairs are appended. A new line inherits its rule's mode /
 * fallback / override lock and takes a free fill-first rank, tracked per append so none can collide.
 */
export function mergeRouteCandidates(
    current: ReadonlyArray<AccessPlanRouteTarget>,
    selected: ReadonlyArray<AccessPlanRouteTarget>,
): AccessPlanRouteTarget[] {
    const routed = new Set<string>();
    const rules = new Map<string, RouteRuleState>();
    current.forEach((target) => {
        const modelKey = requestKey(target.request_model);
        routed.add(pairKey(modelKey, target.channel_id));
        const rule = rules.get(modelKey) ?? { mode: normalizeRouteMode(target.mode), fallback: target.fallback_mode ?? 'return_group', override: target.priority_overridden, ranks: new Set<number>() };
        rule.ranks.add(clampRoutePriority(target.priority));
        rules.set(modelKey, rule);
    });

    const appended: AccessPlanRouteTarget[] = [];
    selected.forEach((line) => {
        const modelKey = requestKey(line.request_model);
        const key = pairKey(modelKey, line.channel_id);
        if (routed.has(key)) return;
        routed.add(key);
        const known = rules.get(modelKey);
        const mode = known ? known.mode : normalizeRouteMode(line.mode);
        const rule: RouteRuleState = known ?? { mode, fallback: line.fallback_mode ?? 'return_group', override: line.priority_overridden, ranks: new Set<number>() };
        rules.set(modelKey, rule);
        const priority = nextRank(mode, clampRoutePriority(line.priority), rule.ranks);
        rule.ranks.add(priority);
        const row: AccessPlanRouteTarget = {
            request_model: line.request_model, channel_id: line.channel_id, upstream_model: line.upstream_model,
            priority, weight: Number(line.weight ?? 1), enabled: line.enabled !== false,
            billing_model_source: line.billing_model_source ?? 'request_model',
            mode, priority_overridden: rule.override ?? (mode !== 1), fallback_mode: rule.fallback,
        };
        if (line.billing_model_override) row.billing_model_override = line.billing_model_override;
        appended.push(row);
    });
    return [...current, ...appended];
}
