import type { ExportProgress } from '@/lib/log-export';

/**
 * 尝试状态
 */
export type AttemptStatus = 'success' | 'failed' | 'circuit_break' | 'skipped' | 'resting' | 'risk_stop';

/**
 * 实时请求状态（SSE 推送）
 */
export interface RequestState {
    client_session_key?: string;
    id: number;
    row_version?: number;
    // 公开 request id = 本请求持久日志 ID 的字符串形式（与 id 这个进程内控制键刻意分开）：
    // 用户拿 wire/历史里的 request id 能把它对回实时行。未分配到持久 ID 时不下发。
    request_id?: string;
    // blocked = 发上游前的审查拦截（后端会发这个终态；旧联合类型漏了它）。
    status: 'running' | 'success' | 'failed' | 'blocked' | 'canceled';
    started_at: string;
    user_id?: number;
    api_key_id?: number;
    // 展示用名字：用户名 / Key 名。普通用户只收到自己的行，管理员按归属看全局；空名后端不下发（omitempty）。
    user_name?: string;
    api_key_name?: string;
    // 调用端 User-Agent 原样快照（512 截断），只用于客户端徽标识别。
    request_user_agent?: string;
    intervention_id?: string;
    rescuable?: boolean;
    model: string;
    endpoint: string;
    // round / sending / target_* / attempts / rescue_rounds 都是**调度事实**：
    // 服务端对普通用户用字段白名单重建 DTO，这些键根本不出现（仍是可选）。
    round?: number;
    target_channel?: string;
    target_model?: string;
    sending?: boolean;
    error?: string;
    finished_at?: string;
    // 终态的统一公开错误码/状态（普通用户可见的唯一错误线索）：上游类失败 → 503/service_unavailable，
    // 网关自身限流 → 429/channel_rate_limited。真实上游状态只在管理员日志里。
    error_status?: number;
    error_code?: string;
    // 服务端给的过期时刻（= finished_at + relay_live_finished_retention_seconds）：
    // 前端只读它，不自己猜 TTL，重连/刷新都不会续期。
    expires_at?: string;
    total_latency_ms?: number;
    // 运行中的实时进度（只在内存；与最终计费无关，计费仍以落库 usage 为准）。
    // output_token_source：''/缺省=未知，estimated=本地估算，upstream_partial=上游流内自报累计。
    output_tokens?: number;
    output_token_source?: 'estimated' | 'upstream_partial';
    // 首个真实业务输出相对开始时刻的毫秒数；心跳不算首字。
    first_output_ms?: number;
    first_output_known?: boolean;
    // 真实进入的救援派发轮数（管理员视图；普通用户收不到）。
    rescue_rounds?: number;
    attempts?: {
        round: number;
        channel_name: string;
        upstream_model?: string;
        status: 'trying' | 'success' | 'error';
        error_msg?: string;
        latency_ms?: number;
    }[];
}

/**
 * 单次渠道尝试信息
 */
export interface ChannelAttempt {
    channel_id: number;
    channel_key_id?: number;
    channel_name: string;
    model_name: string;
    upstream_path?: string;
    attempt_num: number;    // 第几次尝试
    status: AttemptStatus;
    http_status?: number;
    duration: number;       // 耗时(毫秒)
    sticky?: boolean;
    proxy_used?: boolean;   // 该次尝试是否经代理出站
    proxy_source?: string;  // 代理来源: channel / system
    proxy_scheme?: string;  // 代理协议: http / socks5
    proxy_target?: string;  // 代理地址(host:port), 含 SOCKS
    msg?: string;
    output_incomplete_reason?: string;  // 上游未发可识别结束标记(upstream_missing_terminal)；仅被选中的那次成功尝试会带
}

/**
 * 日志数据
 */
/**
 * 一条硬事实校验的结论。
 *
 * 注意 severity 没有 high：后端目前只产出 low/medium。留 low|medium 而不是
 * 泛化成 string，是为了新增等级时 TS 会在这里报错，逼人回来确认 UI 配色。
 */
export interface RelayProbeFinding {
    code: string;
    severity: 'low' | 'medium';
    // confidence 是"这条结论有多可能是真的"：high=数字全部同源可比；
    // medium=存在有界的不可计算量（服务商模板包装、分词器不同族）；low=贴阈值。
    // 旧行没有这个字段（undefined）——渲染成"未评估"，绝不许当成 high。
    confidence?: 'high' | 'medium' | 'low';
    title: string;
    evidence?: Record<string, unknown>;
}

export interface RelayLogAttachment {
    id: number;
    log_id: number;
    attempt: number;
    field: string;
    ordinal: number;
    owner_user_id: number;
    owner_api_key_id: number;
    auth_generation: number;
    state: 'pending' | 'saved' | 'omitted' | 'unavailable' | string;
    reason?: string;
    kind: string;
    hash?: string;
    mime?: string;
    size: number;
    time: number;
    updated_at: number;
}

export interface RelayLogAttachmentView {
    saved: RelayLogAttachment[];
    pending: RelayLogAttachment[];
    omitted: RelayLogAttachment[];
    unavailable: RelayLogAttachment[];
}

export interface RelayLog {
    id: number;
    user_id: number;
    api_key_id: number;
    request_ip?: string;
    time: number;                // 时间戳
    request_source?: string;
    request_endpoint?: string;   // chat / responses / messages / raw protocol name
    request_path?: string;       // original inbound path
    request_user_agent?: string; // 调用端 User-Agent 原样快照(512 截断), 供客户端识别
    request_model_name: string;  // 请求模型名称
    request_api_key_name?: string; // 请求使用的 API Key 名称
    user_name?: string;          // 发起请求的用户名, 仅管理员日志返回
    reasoning_effort?: string;   // 生效的推理/思考强度(经 gpt-5.6 自动抬升后的最终值)
    channel: number;             // 实际使用的渠道ID
    channel_name: string;        // 渠道名称
    channel_key_remark?: string; // 实际使用的渠道 Key 的备注名
    actual_model_name: string;   // 实际使用模型名称
    // 上游响应自报的模型名。管理员日志才有；普通用户摘要故意不带。
    upstream_response_model?: string;
    // 最终发给上游的 service_tier（获胜尝试）；空/缺省=未申请。仅管理员日志返回。
    request_service_tier?: string;
    // 上游最终响应自报的 service_tier；空/缺省=未回报。仅作参考。
    upstream_service_tier?: string;
    // 三态：true=不一致，false=一致，缺省=上游没声明（无法判定）。管理员日志才有。
    upstream_model_mismatch?: boolean;
    // 不一致细分：'alias_variant'=同族别名疑似（剥日期后缀后同族前缀一致）；''/缺省=完全不符。
    upstream_mismatch_code?: string;
    // 模型家族三档判定：''=未判定（旧行）/trusted=无怀疑/suspect=有怀疑/unknown=无法判定。仅管理员日志返回。
    model_family_verdict?: string;
    // 上游自报模型名里剥出的供应商前缀（如 'vercel-deepseek'），无前缀留空。
    model_vendor_hint?: string;
    // 行级行为审计结论（''=未检测；none/unknown/low/medium/high）。只有这行真的被检测过才有值；
    // 本行无值就不再贴任何主动徽标（不回退到定时快检快照）。仅管理员日志返回。
    model_audit_verdict?: string;
    model_audit_score?: number;
    model_audit_finding_n?: number;
    model_audit_trigger?: string;
    model_audit_report?: string;
    // 被动（纯本地）摘要：由已到达的业务回复本地分析得出，非主动检测、非定时快照；
    // status 只允许明确的不适用/证据不足（不得用任何字段冒充本行主动结论）。W2 落地，本轮仅类型。
    // 与 model_audit_*（主动）分开，不写回同一字段。仅管理员日志返回。
    passive_summary?: {
        // v1 → v2：Features 多了 upstream_fingerprint_present / service_tier。
        // 后端聚合按版本分桶，v1 的桶里没有这两项，所以历史行会一直是 v1。
        version: 'v1' | 'v2';
        status: 'not_applicable' | 'insufficient_evidence';
        reason: string;
        language?: 'zh' | 'en' | 'mixed' | 'other';
        features?: {
            chars: number;
            lines: number;
            paragraphs: number;
            code_blocks: number;
            code_ratio: number;
            markdown_lines: number;
            // 这次响应里上游有没有自报 system_fingerprint。
            // 只记"有没有"，故意不记值——该字段逐请求乱跳，当作稳定标识会误判。
            upstream_fingerprint_present?: boolean;
            // 上游自报的服务档位原值（空=没报）。不做解读、不折算。
            service_tier?: string;
        };
    };
    // 硬事实校验结论（纯本地、零上游请求）。空 = 没发现矛盾，
    // **不等于**模型为真——这个体系只能证伪，不能认证。
    passive_probes?: RelayProbeFinding[];
    // 纯被动的"上游后端来源"证据（零额外请求，只看已经落库的字段）。
    // 三源累计分 + 反证。全 0 / 缺省 = 这条日志没提供任何来源方向的证据。
    // 🔴 只能证伪不能认证：分数高不等于"确认是官方"，反证非空说明看着像、
    // 但缺了官方必带的字段。单条日志不够，要聚合多行看。
    passive_source?: {
        anthropic_score?: number;
        // 命中的反证项（缺失了本该有的字段）。
        counter_evidence?: string[];
        // 命中的正向信号，用于排查"为什么给了这个分"。
        signals?: string[];
        // 逐条特征线索。strength=strong/medium 才算「够格出结论」，weak 只做弹层备查；
        // code 的翻译映射见 web/src/lib/passive-verdict.ts 的 PASSIVE_REASON_LABEL_KEY。
        hints?: {
            platform: string;
            strength: 'strong' | 'medium' | 'weak';
            code: string;
            evidence?: string;
        }[];
        // 这条响应出现过的响应头类别（如 openai/anthropic），只列类别、不存原值。
        header_families?: string[];
    };
    input_tokens: number;        // 输入Token
    output_tokens: number;       // 输出Token
    cache_hit_tokens: number;     // 缓存命中Token
    cache_write_tokens: number;   // 缓存写入Token
    cache_input_tokens: number;   // 可参与缓存统计的输入Token
    cache_hit_rate: number;       // 缓存命中率, 0-1
    ftut: number;                // 首字时间(毫秒)
    use_time: number;            // 总用时(毫秒)
    cost: number;                // 消耗费用
    base_input_price?: number;   // 日志记录的基础输入单价($/1M tokens)
    base_output_price?: number;  // 日志记录的基础输出单价($/1M tokens)
    request_content?: string;    // 请求内容, 仅管理员日志详情返回
    // 真实出站请求体（TransformRequest + param_override 之后的字节，按发出去的原样保存，凭据不打码）。
    // 🔴 只有详情返回；由设置项 upstream_request_body_log_enabled 开启，默认关闭。
    // 🔴 **不保证是合法 JSON**：超过 128KB 时尾部会追加"[truncated: N bytes total]"标记，
    //    引用前必须先判截断，不能直接 JSON.parse。
    upstream_request_body?: string;
    // 管理员详情及完整导出：普通模式也可能带 HTTP 失败记录。
    debug_info?: RelayLogDebugInfo;
    // 异步归档侧通道的四态附件视图；仅受权管理员日志详情返回。
    attachments?: RelayLogAttachmentView;
    response_content?: string;   // 响应内容, 仅管理员日志详情返回
    error?: string;              // 错误信息, 普通用户只接收 error_code/error_status
    error_code?: string;
    error_status?: number;
    error_strategy?: string;
    attempts?: ChannelAttempt[]; // 所有尝试记录
    total_attempts?: number;     // 总尝试次数
    output_incomplete?: boolean; // 输出可能不完整；后端计算，完整与摘要 JSON 都带。只描述输出完整性，不参与 severity
    session_key?: string;
    session_source?: string;
    route_sticky_hit?: boolean;
    is_stream?: boolean;
    usage_source?: string;
    usage_missing_reason?: string;
}

export interface RelayLogStorage {
    stored_bytes: number;
    max_bytes: number;
    max_gb: number;
}

/**
 * 日志落库队列的只读健康快照（后端 /log/health，仅管理员）。
 *
 * 用来区分“日志里查不到这条”与“请求根本没发生”：落库跟不上时列表看着一样完整。
 * 计数是进程内的，重启归零；persistence_enabled=false 是主动设置，不是故障。
 */
export interface RelayLogQueueHealth {
    persistence_enabled: boolean;
    pending_count: number;
    pending_capacity: number;
    dropped_total: number;
    write_failure_total: number;
    /** Unix 秒；0 表示本进程内没失败过。 */
    last_write_failure_at: number;
}

export type RelayLogSeverity = 'success' | 'warn' | 'error';

/** 全量严重程度计数（后端 /log/count 返回），用于日志页徽章显示真实总数而非当前页。 */
export interface RelayLogSeverityCounts {
    total: number;
    success: number;
    warn: number;
    error: number;
}

export interface LogListParams {
    page?: number;
    page_size?: number;
    start_time?: number;
    end_time?: number;
    user_id?: number;
    api_key_id?: number;
    request_source?: 'mcp';
    endpoint?: string;
    provider?: string;
    model?: string;
    severity?: string;
    search?: string;
    retried?: boolean;
    hide_model_test?: boolean;
    upstream_model_mismatch?: boolean;
}

export interface LogExportParams {
    start_time?: number;
    end_time?: number;
    user_id?: number;
    api_key_id?: number;
    request_source?: 'mcp';
    endpoint?: string;
    provider?: string;
    model?: string;
    search?: string;
    severity?: string;
    retried?: boolean;
    hide_model_test?: boolean;
    upstream_model_mismatch?: boolean;
    /** 进度回调，每收到一块调一次。 */
    onProgress?: (progress: ExportProgress) => void;
    /** 中断信号：用户关掉导出对话框就真停下来。 */
    signal?: AbortSignal;
}
/** 调试模式下额外记录的协议头（后端 model.RelayLogDebugInfo）。 */
export interface RelayLogDebugHeader {
    name: string;
    value: string;
}

export interface RelayLogDebugRoute {
    stage: 'primary' | 'fallback' | string;
    group_id?: number;
    group_name?: string;
    /** fill_first = 优先；spread = 轮询；spread_tiered = 分层轮询。 */
    mode: string;
    sticky?: boolean;
    candidates: number;
    trace?: string;
}

export interface RelayLogDebugCall {
    channel_id: number;
    channel_name?: string;
    channel_key_id?: number;
    method?: string;
    url?: string;
    start_ms: number;
    header_ms: number;
    status?: number;
    request_headers?: RelayLogDebugHeader[];
    response_headers?: RelayLogDebugHeader[];
    error?: string;
    error_body?: string;
    /** 只有 complete 且没有正文时才表示确实读到了空响应。旧记录可能没有状态。 */
    error_body_state?: 'complete' | 'not_read' | 'incomplete' | 'size_limit' | 'read_error' | 'row_limit' | 'unsupported_encoding' | 'non_text';
    notes?: string[];
}

export interface RelayLogDebugTiming {
    total_ms: number;
    before_send_ms: number;
    header_wait_ms: number;
    first_token_ms: number;
    generation_ms: number;
    upstream_calls: number;
}

export interface RelayLogDebugInfo {
    inbound_headers?: RelayLogDebugHeader[];
    routes?: RelayLogDebugRoute[];
    calls?: RelayLogDebugCall[];
    timing: RelayLogDebugTiming;
    truncated?: boolean;
    dropped_calls?: number;
}

/** /log/model-facets 的一个模型候选。value 是模型名原文（这里不做大小写归一）。 */
export interface RelayLogModelFacetItem {
    value: string;
    /** 当前筛选口径下的真实条数（后端算；0 也是真值，前端不许补正）。 */
    count: number;
    /** 这个名字出现在哪些列：request=请求模型名，actual=实际模型名；缺省=后端未细分。 */
    sources?: Array<'request' | 'actual'>;
}

/**
 * 模型候选响应。has_more 表示按条数倒序截断到 limit 之后还有更多；
 * as_of 是统计时间点（Unix 秒）；source=memory 说明后端手上只有进程内内存记录（未落库）。
 */
export interface RelayLogModelFacetsResponse {
    items: RelayLogModelFacetItem[];
    has_more: boolean;
    as_of: number;
    source: 'persisted' | 'memory';
}

/**
 * 候选查询参数：与 /log/count 同一套筛选 + q（模型名模糊搜）+ limit。
 * 故意没有 model：候选是「当前筛选口径下的统计」，带上 model 就只剩自己一条。
 */
export interface UseLogModelFacetsParams {
    userID?: number;
    apiKeyID?: number;
    requestSource?: 'mcp';
    endpoint?: string;
    provider?: string;
    severity?: string;
    startTime?: number;
    endTime?: number;
    retried?: boolean;
    hideModelTest?: boolean;
    upstreamModelMismatch?: boolean;
    search?: string;
    q?: string;
    limit?: number;
}
