import type { HlwyBaselineSummary } from '@/api/endpoints/model-audit/hooks/hlwy';

type Kind = 'exact' | 'series' | 'fallback' | 'none';
type Match = { baseline: HlwyBaselineSummary | null; matchKind: Kind; reason: string };
const norm = (s?: string) => (s ?? '').trim().split('/').pop()!.trim().toLowerCase();
const series = (s: string) => s.replace(/-(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])$/, '');
export type { HlwyBaselineSummary };
const isBuiltin = (b: HlwyBaselineSummary) => b.source_kind === 'builtin_hlwy' || b.builtin === true;
const stemOf = (b: HlwyBaselineSummary) => norm(b.canonical_stem || b.declared_model);

export function matchHlwyBaseline(modelName: string, upstreamModel: string | undefined,
    baselines: readonly HlwyBaselineSummary[]): Match {
    const available = baselines.filter(b => !b.unavailable);
    const req = norm(modelName), up = norm(upstreamModel), target = up || req;
    if (!target || !available.length) return { baseline: null, matchKind: 'none', reason: 'unavailable' };
    const official = available.filter(isBuiltin);
    if (up && up !== req && official.some(b => stemOf(b) === req)) {
        return { baseline: null, matchKind: 'none', reason: 'version_conflict' };
    }
    const locals = available.filter(b => b.source_kind === 'local_capture' && norm(b.declared_model) === target);
    if (locals.length === 1) return { baseline: locals[0], matchKind: 'exact', reason: 'local_exact' };
    if (locals.length > 1) return { baseline: null, matchKind: 'none', reason: 'version_conflict' };
    const exacts = official.filter(b => stemOf(b) === target);
    if (exacts.length === 1) return { baseline: exacts[0], matchKind: 'exact', reason: up ? 'upstream_exact' : 'request_exact' };
    if (exacts.length > 1) return { baseline: null, matchKind: 'none', reason: 'version_conflict' };
    const family = official.filter(b => (b.canonical_stem && series(norm(b.canonical_stem)) === series(target))
        || norm(b.declared_model) === target);
    const undated = family.find(b => b.canonical_stem && series(norm(b.canonical_stem)) === norm(b.canonical_stem));
    if (family.length) return { baseline: undated ?? (family.length === 1 ? family[0] : null),
        matchKind: 'series', reason: 'series_only' };
    return { baseline: official[0] ?? available[0], matchKind: 'fallback', reason: 'fallback' };
}

export function autoBaselineForModel(modelName: string, baselines: readonly HlwyBaselineSummary[], upstreamModel?: string): string {
    return matchHlwyBaseline(modelName, upstreamModel, baselines).baseline?.id ?? '';
}
