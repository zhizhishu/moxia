/** Raw daily statistics and log-derived usage deliberately remain distinct sources. */
export interface StatsMetrics {
    input_token: number;
    output_token: number;
    input_cost: number;
    output_cost: number;
    wait_time: number;
    request_success: number;
    request_failed: number;
    cache_hit_token: number;
    cache_write_token: number;
    cache_input_token: number;
}

export interface DailyMetrics extends StatsMetrics {
    date?: string;
}

export interface StatsUsage {
    request_success: number;
    request_failed: number;
    input_token: number;
    output_token: number;
    cache_hit_token: number;
    cache_write_token: number;
    cache_input_token: number;
    total_cost: number;
    wait_time: number;
}

export type LogUsage = StatsUsage;

/** Inputs are normalized by each source adapter, preserving its existing fallbacks. */
export function cacheDenominator(input: number, cacheHit: number, cacheWrite: number, cacheInput: number): number {
    const reported = Math.max(0, cacheInput);
    const sum = Math.max(0, cacheHit) + Math.max(0, cacheWrite);
    if (reported > 0) return Math.max(reported, sum);
    if (sum > 0) return Math.max(Math.max(0, input), sum);
    return Math.max(0, input);
}
