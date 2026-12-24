import { cleanOneMillionModelName } from '../../../../lib/model-aliases';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { ChannelBoundPlan } from '../channel-plan-utils';
import type { ChannelFormData } from './types';

export type MappingFields = Pick<ChannelFormData, 'model_mapping' | 'model_mapping_alias_only'>;
export type MappingRow = { id: number; client: string; upstream: string; aliasOnly: boolean };
type Mapping = Record<string, string>;

export function normalizeAliasOnly(raw: readonly string[] | undefined, map: Mapping): string[] {
    return [...new Set((raw ?? []).map((key) => key.trim()).filter((key) =>
        key && Object.hasOwn(map, key) && map[key].trim()))].sort();
}

// 渠道清单保留服务端扩展字段；历史响应可能没有这个数组。
export function readMappingFields(src: { model_mapping?: Mapping }): MappingFields {
    const raw = 'model_mapping_alias_only' in src ? src.model_mapping_alias_only : undefined;
    const list = Array.isArray(raw) ? raw.filter((key): key is string => typeof key === 'string') : [];
    return { model_mapping: src.model_mapping, model_mapping_alias_only: normalizeAliasOnly(list, src.model_mapping ?? {}) };
}

export function rowsOf(data: MappingFields): MappingRow[] {
    const checked = new Set(data.model_mapping_alias_only);
    return Object.entries(data.model_mapping ?? {}).map(([client, upstream], index) => ({
        id: index + 1, client, upstream, aliasOnly: checked.has(client),
    }));
}

export function packRows(rows: readonly MappingRow[]): MappingFields {
    const complete = new Map<string, MappingRow>();
    for (const row of rows) {
        const key = row.client.trim();
        if (key && row.upstream.trim()) complete.set(key, row);
    }
    return {
        model_mapping: Object.fromEntries([...complete].map(([key, row]) => [key, row.upstream.trim()])),
        model_mapping_alias_only: [...complete].filter(([, row]) => row.aliasOnly).map(([key]) => key).sort(),
    };
}

function snapshot(data: MappingFields) {
    const map = data.model_mapping ?? {};
    const entries = Object.keys(map).sort().map((key) => [key, map[key]]);
    return { entries, checked: normalizeAliasOnly(data.model_mapping_alias_only, map) };
}

export function mappingStamp(channelId: number | undefined, data: MappingFields) {
    return JSON.stringify([channelId, snapshot(data)]);
}

export function mappingPatch(before: MappingFields, after: MappingFields): MappingFields {
    const left = snapshot(before);
    const right = snapshot(after);
    const patch: MappingFields = {};
    if (JSON.stringify(left.entries) !== JSON.stringify(right.entries)) patch.model_mapping = after.model_mapping ?? {};
    if (JSON.stringify(left.checked) !== JSON.stringify(right.checked)) patch.model_mapping_alias_only = right.checked;
    return patch;
}

// Go EqualFold / strings.Compare：按整串简单折叠匹配，按 Unicode 码点而非区域设置打破平局。
function folded(name: string) {
    return new RegExp('^' + name.replace(/[.*+?^$()|[\]\\]/g, '\\$&') + '$', 'iu');
}

function byCodePoint(a: string, b: string) {
    const left = Array.from(a);
    const right = Array.from(b);
    for (let i = 0; i < Math.min(left.length, right.length); i++) {
        if (left[i] !== right[i]) return left[i].codePointAt(0)! - right[i].codePointAt(0)!;
    }
    return left.length - right.length;
}

export function lookupOne(map: Mapping, name: string) {
    const exact = name.trim();
    if (!exact) return;
    let key = exact;
    if (!Object.hasOwn(map, exact)) {
        const pattern = folded(exact);
        const candidates = Object.keys(map).filter((candidate) => pattern.test(candidate.trim()));
        if (!candidates.length) return;
        key = candidates.sort((a, b) => {
            const left = a.trim(), right = b.trim();
            if (left === right) return byCodePoint(a, b);
            return left === exact ? -1 : right === exact ? 1 : byCodePoint(left, right);
        })[0];
    }
    const upstream = map[key].trim();
    if (upstream) return { key: key.trim(), upstream };
}

// [1m] 只用于匹配授权，不改线路上实际发送的 RHS。
export function modelIdentity(raw: string) {
    let name = raw.trim();
    while (/\[1m\]\s*\[1m\]$/i.test(name)) name = name.slice(0, -4).trim();
    if (/^claude-opus\s*\[1m\]$/i.test(name)) return 'claude-opus-4-8';
    return cleanOneMillionModelName(name.replace(/\s+\[1m\]$/i, '[1m]')).trim().toLowerCase();
}

export function mappingExposure(selected: readonly string[], data: MappingFields) {
    const map = data.model_mapping ?? {};
    const direct = new Map<string, string>();
    for (const name of selected) {
        const id = modelIdentity(name);
        if (id && !direct.has(id)) direct.set(id, name.trim());
    }
    const aliases = Object.keys(map).filter((key) => key.trim() && direct.has(modelIdentity(map[key])));
    // 配置和管理检索保留每种拼法；对外清单按新建规则口径只取最小有效键。
    const displayed = new Map<string, string>();
    for (const alias of aliases) {
        const id = modelIdentity(alias);
        const previous = displayed.get(id);
        if (!previous || byCodePoint(alias, previous) < 0) displayed.set(id, alias);
    }
    const hiddenIds = new Set<string>();
    for (const key of normalizeAliasOnly(data.model_mapping_alias_only, map)) {
        const id = modelIdentity(map[key]);
        if (!folded(modelIdentity(key)).test(id)) hiddenIds.add(id);
    }
    const hidden: string[] = [];
    const visible: string[] = [];
    for (const [id, name] of direct) {
        if (displayed.has(id)) continue;
        (hiddenIds.has(id) ? hidden : visible).push(name);
    }
    return { aliases, visible: [...visible, ...displayed.values()], hidden };
}

type Warning = 'mapPartial' | 'mapDuplicate' | 'mapInactive' | 'mapCase' | 'mapSelf' | 'mapShadow' | 'mapOneHop';
type Peer = { id: number; name: string; selected: string[]; mapping: Mapping };
export type Insight = {
    live: boolean;
    saved: boolean;
    plans: ChannelBoundPlan[];
    peers: { id: number; name: string; upstream: string; conflict: boolean }[];
    warnings: Warning[];
};

export function mappingInsights(
    rows: readonly MappingRow[], selected: readonly string[], channelId: number | undefined,
    plans: readonly AccessPlan[], peers: readonly Peer[],
) {
    const map = packRows(rows).model_mapping ?? {};
    const saved = typeof channelId === 'number' && Number.isFinite(channelId) && channelId > 0;
    const enabled = new Set(selected.map(modelIdentity).filter(Boolean));
    const insights = new Map<number, Insight>();
    const last = new Map<string, number>();
    for (const row of rows) {
        if (row.client.trim() && row.upstream.trim()) last.set(row.client.trim(), row.id);
    }
    for (const row of rows) {
        const key = row.client.trim();
        const upstream = row.upstream.trim();
        const warnings: Warning[] = [];
        const info: Insight = { live: false, saved, plans: [], peers: [], warnings };
        insights.set(row.id, info);
        if (!key || !upstream) {
            if (key || upstream || row.aliasOnly) warnings.push('mapPartial');
            continue;
        }
        const same = folded(key);
        const id = modelIdentity(upstream);
        if (rows.some((other) => other.id !== row.id && other.client.trim() === key && other.upstream.trim())) warnings.push('mapDuplicate');
        if (Object.keys(map).some((name) => name !== key && same.test(name))) warnings.push('mapCase');
        if (!enabled.has(id)) warnings.push('mapInactive');
        if (id === modelIdentity(key)) warnings.push('mapSelf');
        else {
            if (enabled.has(modelIdentity(key))) warnings.push('mapShadow');
            if (lookupOne(map, upstream)) warnings.push('mapOneHop');
        }
        if (last.get(key) !== row.id) continue;
        if (channelId && enabled.has(id)) {
            for (const plan of plans) {
                const matched = plan.route_targets?.some((target) =>
                    target.enabled && target.channel_id === channelId && same.test(target.request_model.trim()) &&
                    lookupOne(map, target.request_model)?.key === key && target.upstream_model.trim() === upstream);
                if (matched) info.plans.push({ id: plan.id, label: plan.display_name?.trim() || plan.slug || '#' + plan.id, enabled: true });
            }
            info.live = info.plans.length > 0;
        }
        for (const peer of peers) {
            const hit = lookupOne(peer.mapping, key);
            if (!hit || !peer.selected.some((name) => modelIdentity(name) === modelIdentity(hit.upstream))) continue;
            info.peers.push({ id: peer.id, name: peer.name, upstream: hit.upstream, conflict: hit.upstream !== upstream });
        }
    }
    return insights;
}
