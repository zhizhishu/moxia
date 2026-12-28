import type { RoutingTrace } from '@/api/endpoints/routing';
import { cleanOneMillionModelName } from '@/lib/model-aliases';

export type AttemptMark = { status: 'trying' | 'success' | 'error'; at: number };
export type CanvasActivity = ReadonlyMap<string, AttemptMark>;

export function laneKey(request: string, channel: number, wire: string) {
    return JSON.stringify([cleanOneMillionModelName(request.trim()).toLowerCase(), channel, cleanOneMillionModelName(wire.trim())]);
}

// A configured candidate, a similarly named plan and a winner on a different
// attempt are never evidence for a lane. Prefer a live attempt over a past one.
export function canvasActivity(routes: readonly RoutingTrace[], planID: number, now: number): CanvasActivity {
    const index = new Map<string, AttemptMark>();
    for (const route of routes) {
        if (route.canvas_plan_id !== planID || planID <= 0 || route.hydrated) continue;
        for (const attempt of route.tries ?? []) {
            if (attempt.race_mode || !attempt.route_model || !attempt.channel_id || !attempt.upstream_model) continue;
            const live = !route.done && !attempt.done && attempt.status === 'trying';
            const status = live ? 'trying' : attempt.done ? attempt.status : '';
            if (status !== 'trying' && status !== 'success' && status !== 'error') continue;
            const at = Date.parse((live ? attempt.started_at : attempt.finished_at) ?? '');
            if (!Number.isFinite(at) || (!live && (at > now + 5000 || now - at > 60_000))) continue;
            const key = laneKey(attempt.route_model, attempt.channel_id, attempt.upstream_model);
            const previous = index.get(key);
            if (previous && ((previous.status === 'trying' && !live) ||
                ((previous.status === 'trying') === live && previous.at >= at))) continue;
            index.set(key, { status, at });
        }
    }
    return index;
}

export function sameActivity(a: CanvasActivity, b: CanvasActivity) {
    if (a.size !== b.size) return false;
    for (const [key, value] of a) {
        const old = b.get(key);
        if (!old || value.status !== old.status || value.at !== old.at) return false;
    }
    return true;
}

export function activityTime(mark: AttemptMark) {
    const d = new Date(mark.at);
    return [d.getHours(), d.getMinutes(), d.getSeconds()].map(n => String(n).padStart(2, '0')).join(':');
}
