import type { RequestState } from './types';

export interface LiveFrame {
    epoch: string;
    watermark: number;
    kind: 'reset' | 'snapshot' | 'ready' | 'delta' | 'clock';
    server_now_ms: number;
    rows?: RequestState[];
    evicted?: number[];
}

// One instance per EventSource. The previous connection's callbacks cannot
// write here. Missing history is never inferred from the global request ID.
export class LiveView {
    private rows = new Map<number, RequestState>();
    private epoch = '';
    private watermark = 0;
    private server = 0;
    private received = 0;
    ready = false;
    hasGap = false;

    now(tick: number) { return this.server + Math.max(0, tick - this.received); }

    accept(f: LiveFrame, tick: number): 'gap' | 'changed' | 'skip' {
        if (!f || typeof f.epoch !== 'string' || !f.epoch || !Number.isSafeInteger(f.watermark)
            || f.watermark < 1 || !Number.isFinite(f.server_now_ms)) return 'gap';
        if (this.epoch && this.epoch !== f.epoch) return 'gap';
        if (f.watermark <= this.watermark) return 'skip';
        if (f.watermark !== this.watermark + 1 || (!this.epoch) !== (f.kind === 'reset')) return 'gap';
        if (!['reset', 'snapshot', 'ready', 'delta', 'clock'].includes(f.kind)) return 'gap';
        if ((f.kind === 'snapshot' || f.kind === 'ready') && this.ready) return 'gap';
        if ((f.kind === 'delta' || f.kind === 'clock') && !this.ready) return 'gap';
        const rows = f.rows ?? [], evicted = f.evicted ?? [];
        if (!Array.isArray(rows) || !Array.isArray(evicted) || rows.length + evicted.length > 64
            || rows.some(row => !row || !Number.isSafeInteger(row.id) || !Number.isSafeInteger(row.row_version)
                || (row.row_version ?? 0) < 1) || evicted.some(id => !Number.isSafeInteger(id))) return 'gap';
        this.server = this.epoch ? Math.max(this.now(tick), f.server_now_ms) : f.server_now_ms;
        this.received = tick;
        this.epoch = f.epoch;
        this.watermark = f.watermark;
        for (const row of rows) {
            const old = this.rows.get(row.id);
            if (!old || row.row_version! > old.row_version!) this.rows.set(row.id, row);
        }
        for (const id of evicted) this.rows.delete(id);
        if (evicted.length) this.hasGap = true;
        if (f.kind === 'ready') this.ready = true;
        return this.ready && f.kind !== 'clock' ? 'changed' : 'skip';
    }

    // Expired versions disappear with their rows. No unbounded parallel index.
    visible(tick: number) {
        const now = this.now(tick);
        let nextExpiry = Infinity;
        for (const [id, row] of this.rows) {
            if (row.status === 'running' || !row.expires_at) continue;
            const expires = Date.parse(row.expires_at);
            if (expires <= now) this.rows.delete(id);
            else if (Number.isFinite(expires)) nextExpiry = Math.min(nextExpiry, expires);
        }
        return { rows: Array.from(this.rows.values()), nextIn: nextExpiry - now };
    }
}
