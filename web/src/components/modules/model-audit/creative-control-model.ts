import type { CreativeItem, CreativeView, CreativeProgress, RoundAction } from '@/api/endpoints/model-audit';

export const terminal = (s: string) => ['done','invalid','failed','timeout','canceled'].includes(s);
export const active = (s: string) => ['pending','running','paused','retry_wait'].includes(s);
export const retryable = (s: string) => ['failed','invalid','timeout'].includes(s);
export const generationOf = (i: { generation?: number }) => Number.isSafeInteger(i.generation) && Number(i.generation) > 0 ? Number(i.generation) : 1;
export const artifactKey = (i: { id: number; generation?: number }) => i.id + ':' + generationOf(i);
export const controlReady = (v: CreativeView | undefined): v is CreativeProgress =>
    !!v && !Array.isArray(v) && ['open','paused','stopped'].includes(v.mode) &&
    Number.isInteger(v.revision) && v.revision > 0 && Array.isArray(v.allowed_actions) &&
    v.items.every(i => active(i.status) || terminal(i.status));

export function mergeRound(v: CreativeView | undefined, details?: CreativeItem[]): CreativeItem[] {
    if (!v) return [];
    if (Array.isArray(v)) return v;
    const full = new Map(details?.map(i => [artifactKey(i), i]));
    return v.items.map(row => {
        const detail = full.get(artifactKey(row));
        const match = detail?.round_id === row.round_id && detail.status === row.status ? detail : undefined;
        return { ...match, ...row, content: match?.content ?? '', raw: match?.raw ?? '', png_size: Math.max(match?.png_size ?? 0, row.png_size ?? 0) };
    });
}
export function terminalStamp(v: CreativeView | undefined) {
    return !v || Array.isArray(v) ? '' : v.items.filter(i => terminal(i.status))
        .map(i => artifactKey(i) + ':' + i.status).sort().join('|');
}
export function mayRound(p: CreativeProgress, a: RoundAction, remaining?: number) {
    if (!p.allowed_actions.includes(a)) return false;
    const rows = p.items;
    if (a === 'retry-failed') {
        const n = rows.filter(i => retryable(i.status)).length;
        return n > 0 && rows.every(i => terminal(i.status)) && remaining !== undefined && remaining >= n;
    }
    if (a === 'resume') return p.mode === 'paused' && rows.some(i => i.status === 'paused');
    if (a === 'pause') return p.mode === 'open' && rows.some(i => i.status === 'pending' || i.status === 'retry_wait');
    return rows.some(i => active(i.status));
}
export function secondsToRetry(at: string | undefined, serverMs: number) {
    const diff = Date.parse(at ?? '') - serverMs;
    return Number.isFinite(diff) ? Math.max(0, Math.ceil(diff / 1000)) : null;
}
