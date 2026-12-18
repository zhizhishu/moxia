// Counts describe fetched records, not the server's entire queue.
// Pausing is not paused: the in-flight cell may still finish.
export type JobPhase = 'running' | 'queued' | 'pausing' | 'paused';

export function auditJobPhase(status: string): JobPhase | null {
    switch (status) {
        case 'pending': case 'queued': return 'queued';
        case 'running': case 'pausing': case 'paused': return status;
        default: return null;
    }
}

export function recentJobCounts(jobs: readonly { status: string }[] | undefined, failed: boolean) {
    if (!jobs || failed) return null;
    const counts = { running: 0, queued: 0, pausing: 0, paused: 0, total: 0 };
    for (const job of jobs) {
        const phase = auditJobPhase(job.status);
        if (phase) { counts[phase]++; counts.total++; }
    }
    return counts;
}

export function recentActiveRounds(rounds: readonly { active: number }[] | undefined, failed: boolean) {
    if (!rounds || failed) return null;
    if (!rounds.every((row) => Number.isSafeInteger(row.active) && row.active >= 0)) return null;
    return rounds.filter((round) => round.active > 0).length;
}

export function hlwyControl(status: string) {
    const phase = auditJobPhase(status);
    if (phase === 'running' || phase === 'queued') return 'pause';
    if (phase === 'paused') return 'resume';
    return null;
}

export function matchReasonKey(reason: string) {
    switch (reason) {
        case 'upstream_exact': case 'request_exact': case 'local_exact':
        case 'series_only': case 'version_conflict': case 'fallback': case 'unavailable':
            return reason;
        default: return 'unavailable';
    }
}

/** Labels must be the snapshot recorded for this run, never today's channel mapping. */
export function recordedHlwyIdentity(summary: unknown): { upstream?: string; baseline?: string } {
    const value = (obj: object, key: string): string | undefined => {
        const raw: unknown = Reflect.get(obj, key);
        return typeof raw === 'string' && raw.trim() ? raw : undefined;
    };
    if (!summary || typeof summary !== 'object') return {};
    return { upstream: value(summary, 'upstream_model'), baseline: value(summary, 'chosen_baseline_id') };
}
