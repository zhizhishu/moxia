import type { User } from '@/api/endpoints/user';
import type { RoutingTrace, RoutingUserSeen } from '@/api/endpoints/routing';
import { callerColor } from './flight-geometry';
import {
    buildChannelHealthList,
    callerKeyOf,
    callerSubtitleOf,
    callerTitleOf,
    formatCostUsd,
    formatDurationMs,
    maskText,
    type Translate,
} from './decision-copy';
import type { StageAccount, StageCaller, StageContext, StageTiming } from './stage-view';
import type { ChannelHealthRow, MetricId, RequestRow, RequestStatus } from './history-panels';

export interface RankedUser {
    id: number;
    username: string;
    role: string;
    recent: number;
}

const SILENT_THRESHOLD_MS = 15000;

export function rankUsers(users: readonly User[], seen: readonly RoutingUserSeen[]): RankedUser[] {
    const recent = new Map<number, number>();
    for (const item of seen) recent.set(item.user_id, item.request_count ?? 0);
    const ranked: RankedUser[] = users.map((u) => ({
        id: u.id,
        username: u.username,
        role: u.role,
        recent: recent.get(u.id) ?? 0,
    }));
    for (const item of seen) {
        if (item.user_id <= 0 || ranked.some((u) => u.id === item.user_id)) continue;
        ranked.push({ id: item.user_id, username: item.user_name || `#${item.user_id}`, role: '', recent: item.request_count ?? 0 });
    }
    return ranked.sort((a, b) => b.recent - a.recent || a.username.localeCompare(b.username));
}

export function traceStatusOf(trace: RoutingTrace): RequestStatus {
    if (!trace.done) return 'running';
    if (trace.status === 'canceled') return 'canceled';
    if (trace.status === 'success' || trace.status === 'ok') return 'answered';
    return 'failed';
}

export function formatClock(iso?: string): string {
    if (!iso) return '--:--:--';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '--:--:--';
    return d.toTimeString().slice(0, 8);
}

export function traceMetric(trace: RoutingTrace, id: MetricId): string {
    const totalMs = trace.total_ms ?? 0;
    const output = trace.output_tokens || trace.est_output_tokens || 0;
    switch (id) {
        case 'duration':
            return totalMs > 0 ? formatDurationMs(totalMs) : '-';
        case 'ttft':
            return (trace.ttft_ms ?? 0) > 0 ? formatDurationMs(trace.ttft_ms ?? 0) : '-';
        case 'tokens': {
            const sum = (trace.input_tokens ?? 0) + output;
            return sum > 0 ? String(sum) : '-';
        }
        case 'cache': {
            const sum = (trace.cache_read_tokens ?? 0) + (trace.cache_write_tokens ?? 0);
            return sum > 0 ? String(sum) : '-';
        }
        case 'speed':
            return output > 0 && totalMs > 0 ? `${Math.round((output / totalMs) * 1000)} tok/s` : '-';
        case 'cost':
            return (trace.cost ?? 0) > 0 ? formatCostUsd(trace.cost ?? 0) : '$0';
    }
}

export function buildStageFromTraces(
    focus: RoutingTrace | undefined,
    allRoutes: readonly RoutingTrace[],
    mask: boolean,
    nowMs: number,
    t: Translate
): { callers: StageCaller[]; accounts: StageAccount[]; timing?: StageTiming; context?: StageContext } {
    const active = allRoutes.filter((r) => !r.done);
    const callerSource = active.length > 0 ? active : focus ? [focus] : [];
    const callers: StageCaller[] = [];
    const seenCaller = new Set<string>();
    for (const trace of callerSource) {
        const key = callerKeyOf(trace);
        if (seenCaller.has(key)) continue;
        seenCaller.add(key);
        const label = trace.client_label || '';
        callers.push({
            key,
            title: callerTitleOf(trace, mask, t('unknownUser')),
            subtitle: callerSubtitleOf(trace, mask),
            color: callerColor(key),
            clientLabel: label,
            type: /claude|codex|cursor|cline|opencode|roo|antigravity/i.test(label) ? 'agent' : 'client',
            model: trace.model,
            effort: trace.reasoning_effort || '',
            isYou: false,
        });
    }

    const accMap = new Map<number, StageAccount>();
    const focusColor = focus ? callerColor(callerKeyOf(focus)) : 'var(--rt-accent)';
    const runningTryCount = (focus?.tries ?? []).filter((tr) => !tr.done).length;

    const addCandidates = (trace: RoutingTrace, isFocus: boolean) => {
        const cColor = callerColor(callerKeyOf(trace));
        for (const cand of trace.candidates ?? []) {
            if (!cand.channel_id) continue;
            if (!accMap.has(cand.channel_id)) {
                const untilMs = cand.cooldown_until ? Date.parse(cand.cooldown_until) : 0;
                const restMs = Math.max(cand.cooldown_ms ?? 0, untilMs > nowMs ? untilMs - nowMs : 0);
                accMap.set(cand.channel_id, {
                    channelId: cand.channel_id,
                    key: `ch-${cand.channel_id}`,
                    channel: cand.channel_name || `#${cand.channel_id}`,
                    model: cand.upstream_model || trace.served_model || trace.model,
                    state: cand.tripped ? 'tripped' : restMs > 0 ? 'cooldown' : 'healthy',
                    restMs,
                    priority: cand.priority ?? cand.channel_priority ?? 0,
                    availableKeys: cand.available_keys ?? 0,
                    sticky: Boolean(cand.sticky),
                    racing: false,
                    lit: false,
                    live: false,
                    color: cColor,
                });
            }
            if (isFocus && cand.sticky) {
                const existing = accMap.get(cand.channel_id);
                if (existing) existing.sticky = true;
            }
        }
        for (const attempt of trace.tries ?? []) {
            if (!attempt.channel_id) continue;
            let row = accMap.get(attempt.channel_id);
            if (!row) {
                row = {
                    channelId: attempt.channel_id,
                    key: `ch-${attempt.channel_id}`,
                    channel: attempt.channel_name || `#${attempt.channel_id}`,
                    model: attempt.upstream_model || trace.served_model || trace.model,
                    state: 'healthy',
                    restMs: 0,
                    priority: 0,
                    availableKeys: 0,
                    sticky: Boolean(attempt.sticky),
                    racing: Boolean(attempt.race_mode),
                    lit: false,
                    live: false,
                    color: cColor,
                };
                accMap.set(attempt.channel_id, row);
            }
            if (!isFocus && trace.done) continue;
            const startedMs = attempt.started_at ? Date.parse(attempt.started_at) : nowMs;
            const ageMs = Math.max(0, nowMs - (Number.isFinite(startedMs) ? startedMs : nowMs));
            const lastActivity = trace.content_at && trace.content_at > 0 ? trace.content_at : startedMs;
            const silent = !attempt.done && nowMs - lastActivity > SILENT_THRESHOLD_MS;
            const pickStatus: RequestStatus = !attempt.done
                ? 'running'
                : attempt.status === 'success'
                  ? 'answered'
                  : attempt.status === 'skipped'
                    ? 'skipped'
                    : 'failed';
            row.lit = true;
            row.live = row.live || !attempt.done;
            row.color = isFocus ? focusColor : cColor;
            row.racing = row.racing || Boolean(attempt.race_mode) || (isFocus && runningTryCount > 1 && !attempt.done);
            row.pick = {
                status: pickStatus,
                silent,
                bytes: trace.bytes_sent ?? 0,
                tokens: (trace.output_tokens || trace.est_output_tokens || 0) + (trace.input_tokens ?? 0),
                ageMs,
                error: mask && attempt.error_msg ? maskText(attempt.error_msg) : attempt.error_msg,
            };
        }
    };

    if (focus) addCandidates(focus, true);
    for (const liveTrace of active) {
        if (focus && liveTrace.id === focus.id) continue;
        addCandidates(liveTrace, false);
    }

    const timing: StageTiming | undefined =
        focus && (focus.total_ms ?? 0) > 0
            ? {
                  gatewayMs: focus.gateway_ms ?? Math.max(0, (focus.total_ms ?? 0) - (focus.upstream_ms ?? 0)),
                  upstreamMs: focus.upstream_ms ?? focus.total_ms ?? 0,
                  totalMs: focus.total_ms ?? 0,
              }
            : undefined;
    const focusCallerKey = focus ? callerKeyOf(focus) : '';
    const sessionSeries = focus
        ? [...allRoutes]
              .filter((tr) => callerKeyOf(tr) === focusCallerKey)
              .reverse()
              .slice(-16)
              .map((tr) => ({
                  id: tr.id,
                  tokens: tr.prompt?.tokens || (tr.input_tokens ?? 0) + (tr.cache_read_tokens ?? 0) + (tr.cache_write_tokens ?? 0),
                  window: tr.prompt?.window || 0,
                  time: formatClock(tr.started_at),
              }))
              .filter((pt) => pt.tokens > 0)
        : undefined;
    const context: StageContext | undefined = focus
        ? {
              model: focus.served_model || focus.model,
              callerLabel: focus.client_label || undefined,
              prompt: focus.prompt,
              inputTokens: focus.input_tokens ?? 0,
              outputTokens: focus.output_tokens || focus.est_output_tokens || 0,
              cacheReadTokens: focus.cache_read_tokens ?? 0,
              cacheWriteTokens: focus.cache_write_tokens ?? 0,
              live: !focus.done,
              activeTraceId: focus.id,
              sessionSeries,
          }
        : undefined;

    return { callers, accounts: [...accMap.values()], timing, context };
}

/** 行与分组用户名：打码时只留首个 Unicode 码点，别让全名从 title 漏出。 */
function maskUserName(name: string): string {
    const trimmed = name.trim();
    return trimmed ? `${Array.from(trimmed)[0]}***` : '';
}

export function buildRequestRows(routes: readonly RoutingTrace[], mask: boolean, t: Translate): RequestRow[] {
    return routes.map((trace) => {
        const cKey = callerKeyOf(trace);
        const tries = trace.tries ?? [];
        const lastTry = tries[tries.length - 1];
        const channel = lastTry?.channel_name || (lastTry?.channel_id ? `#${lastTry.channel_id}` : '-');
        const rawUserTitle = trace.user_name || t('unknownUser');
        return {
            id: trace.id,
            time: formatClock(trace.started_at),
            callerKey: cKey,
            callerTitle: callerTitleOf(trace, mask, t('unknownUser')),
            callerSubtitle: callerSubtitleOf(trace, mask),
            callerColor: callerColor(cKey),
            clientLabel: trace.client_label || '',
            userKey: trace.user_id ? `user:${trace.user_id}` : 'user:0',
            userTitle: mask ? maskUserName(rawUserTitle) : rawUserTitle,
            model: trace.served_model || trace.model,
            channel,
            retries: Math.max(0, tries.length - 1),
            status: traceStatusOf(trace),
            hydrated: Boolean(trace.hydrated),
            durationMs: trace.total_ms ?? 0,
            metrics: {
                duration: traceMetric(trace, 'duration'),
                ttft: traceMetric(trace, 'ttft'),
                tokens: traceMetric(trace, 'tokens'),
                cache: traceMetric(trace, 'cache'),
                speed: traceMetric(trace, 'speed'),
                cost: traceMetric(trace, 'cost'),
            },
        };
    });
}

export function buildHealthRows(routes: RoutingTrace[]): ChannelHealthRow[] {
    return buildChannelHealthList(routes).map((item) => ({
        key: `health-${item.channelId}`,
        channel: item.channelName,
        model: item.models[0] ?? '',
        state: item.status,
        ok: item.okCount,
        err: item.errCount,
    }));
}
