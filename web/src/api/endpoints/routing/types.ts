/**
 * 实时路由（Live Routing）的 SSE / 快照载荷：JSON 一律 snake_case，
 * 与后端 internal/relay/routing_trace.go 字段一一对应。
 */

/** 候选渠道：本次请求挑出的渠道，以及它被排序/跳过时的现场。 */
export interface RoutingCandidate {
    channel_id: number;
    channel_name: string;
    channel_type: number;
    upstream_model?: string;
    priority?: number;
    channel_priority?: number;
    weight?: number;
    sticky?: boolean;
    tripped?: boolean;
    cooldown_ms?: number;
    /** RFC3339 冷却结束时间。 */
    cooldown_until?: string;
    available_keys?: number;
    skip_reason?: string;
}

/** 一次尝试：试的哪个渠道、第几轮、结果与耗时。 */
export interface RoutingTry {
    route_model?: string;
    channel_id: number;
    channel_name?: string;
    channel_type?: number;
    upstream_model?: string;
    round: number;
    started_at: string;
    finished_at?: string;
    done: boolean;
    /** trying | success | error | skipped | circuit_open | resting | risk_stop */
    status: string;
    /** 上游 HTTP 状态码；没拿到响应时缺省。 */
    http_status?: number;
    error_msg?: string;
    latency_ms?: number;
    ttft_ms?: number;
    cooldown_sec?: number;
    race_mode?: boolean;
    sticky?: boolean;
}

/** 单项上下文提示组成估算（只含类别/工具名与估算 token，不含任何正文）。 */
export interface RoutingPromptItem {
    name: string;
    tokens: number;
    tag?: string;
    n?: number;
}

export interface RoutingPromptPart {
    kind: string;
    tokens: number;
    items?: RoutingPromptItem[];
}

export interface RoutingPrompt {
    window: number;
    window_model?: string;
    usage_estimated?: boolean;
    window_source?: 'channel' | 'models.dev' | 'snapshot' | 'estimate';
    max_input?: number;
    max_output?: number;
    tokens: number;
    parts: RoutingPromptPart[];
}

/** 一条请求的路由轨迹；同一 id 的后续更新带更大的 seq。 */
export interface RoutingTrace {
    canvas_plan_id?: number;
    id: number;
    /** 同一 id 的更新水位，只进不退；缺省时按到达顺序。 */
    seq?: number;
    started_at?: string;
    finished_at?: string;
    done: boolean;
    /** running | success | failed | canceled | blocked */
    status?: string;
    http_status?: number;
    error?: string;
    hydrated?: boolean;
    user_id?: number;
    user_name?: string;
    api_key_id?: number;
    api_key_name?: string;
    client_label?: string;
    client_ip?: string;
    endpoint?: string;
    session_key?: string;
    model: string;
    reasoning_effort?: string;
    access_plan_name?: string;
    group_name?: string;
    route_mode?: string;
    sticky_enabled?: boolean;
    sticky_hit?: boolean;
    candidates?: RoutingCandidate[];
    tries?: RoutingTry[];
    bytes_sent?: number;
    /** 最近内容字节到达时间，Unix 毫秒时间戳。 */
    content_at?: number;
    est_output_tokens?: number;
    ttft_ms?: number;
    total_ms?: number;
    gateway_ms?: number;
    upstream_ms?: number;
    input_tokens?: number;
    /** Prompt including cache reads and writes exactly once. */
    prompt_tokens?: number;
    rerouted?: boolean;
    output_tokens?: number;
    cache_read_tokens?: number;
    cache_write_tokens?: number;
    cost?: number;
    served_model?: string;
    prompt?: RoutingPrompt;
}

/** 快照里的汇总计数。 */
export interface RoutingSummary {
    total: number;
    rerouted: number;
    errors: number;
}

/** 用户选择器用到的已见调用方。 */
export interface RoutingUserSeen {
    user_id: number;
    user_name?: string;
    request_count: number;
}

/** GET /api/v1/routing/snapshot 与 SSE 'snapshot' 事件的完整载荷。 */
export interface RoutingSnapshot {
    canvas_plan_id?: number;
    /** 服务端时钟，毫秒时间戳，用于算本地偏移。 */
    server_time_ms: number;
    gateway_label: string;
    routes: RoutingTrace[];
    summary: RoutingSummary;
    users_seen: RoutingUserSeen[];
}
