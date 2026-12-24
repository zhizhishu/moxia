import type { Channel, ChannelKey, UpdateChannelRequest } from '@/api/endpoints/channel';
import type { ChannelKeyFormItem } from './form/types';

type KeySource = Pick<Channel, 'id' | 'keys'>;
type KeyEditBase = { channelId: number; keys: ChannelKey[] };
type KeyPatch = Pick<UpdateChannelRequest, 'keys_to_add' | 'keys_to_update' | 'keys_to_delete'>;
type KeyEditResult = { conflict: true } | { conflict: false; patch: KeyPatch };

/** Copy once at edit entry; later list polling cannot change the comparison baseline. */
export function captureKeyEditBase(channel: KeySource): KeyEditBase {
    return { channelId: channel.id, keys: (channel.keys ?? []).map((key) => ({ ...key })) };
}

/** Separate the mutable form rows from the private comparison snapshot. */
export function keyEditRows(base: KeyEditBase): ChannelKeyFormItem[] {
    return base.keys.length > 0 ? base.keys.map((key) => ({
        id: key.id,
        enabled: key.enabled,
        channel_key: key.channel_key,
        status_code: key.status_code,
        last_use_time_stamp: key.last_use_time_stamp,
        total_cost: key.total_cost,
        remark: key.remark,
    })) : [{ enabled: true, channel_key: '', remark: '' }];
}

/** Runtime counters may change freely; identity and editable configuration may not. */
function sameConfiguration(before: ChannelKey, live: ChannelKey): boolean {
    return before.channel_id === live.channel_id && before.channel_key === live.channel_key
        && before.enabled === live.enabled && (before.remark ?? '') === (live.remark ?? '');
}

export function keyEditBaseChanged(base: KeyEditBase, latest: KeySource): boolean {
    const live = new Map((latest.keys ?? []).map((key) => [key.id, key]));
    if (latest.id !== base.channelId || new Set(base.keys.map((key) => key.id)).size !== base.keys.length || live.size !== (latest.keys ?? []).length) return true;
    return base.keys.some((key) => {
        const current = live.get(key.id);
        return !current || !sameConfiguration(key, current);
    });
}

/**
 * Calculate edits against the snapshot, never against fresh props. Fresh keys only guard
 * conflicts (removed/replaced/modified rows, duplicate newly added value); never become
 * a deletion candidate. Do not send any part of a stale patch.
 */
export function keyEditPatch(base: KeyEditBase, draft: ChannelKeyFormItem[], latest: KeySource): KeyEditResult {
    const conflict: KeyEditResult = { conflict: true };
    const original = new Map(base.keys.map((key) => [key.id, key]));
    const live = new Map((latest.keys ?? []).map((key) => [key.id, key]));
    if (keyEditBaseChanged(base, latest)) return conflict;
    const concurrentlyAdded = new Set([...live.values()].filter((key) => !original.has(key.id)).map((key) => key.channel_key.trim()));
    const seen = new Set<number>();
    const add: NonNullable<KeyPatch['keys_to_add']> = [];
    const update: NonNullable<KeyPatch['keys_to_update']> = [];
    for (const row of draft) {
        if (row.id === undefined || row.id === 0) {
            if (!row.channel_key.trim()) continue;
            if (concurrentlyAdded.has(row.channel_key.trim())) return conflict;
            add.push({ enabled: row.enabled, channel_key: row.channel_key, remark: row.remark ?? '' });
            continue;
        }
        const before = original.get(row.id);
        if (!before || seen.has(row.id)) return conflict;
        seen.add(row.id);
        const changed: NonNullable<KeyPatch['keys_to_update']>[number] = { id: row.id };
        if (row.enabled !== before.enabled) changed.enabled = row.enabled;
        if ((row.remark ?? '') !== (before.remark ?? '')) changed.remark = row.remark ?? '';
        if (row.channel_key !== before.channel_key) {
            if (concurrentlyAdded.has(row.channel_key.trim())) return conflict;
            changed.channel_key = row.channel_key;
        }
        if (Object.keys(changed).length > 1) update.push(changed);
    }
    const deleted = base.keys.filter((key) => !seen.has(key.id)).map((key) => key.id);
    const patch: KeyPatch = {};
    if (add.length > 0) patch.keys_to_add = add;
    if (update.length > 0) patch.keys_to_update = update;
    if (deleted.length > 0) patch.keys_to_delete = deleted;
    return { conflict: false, patch };
}
