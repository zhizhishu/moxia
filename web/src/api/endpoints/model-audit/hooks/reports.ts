import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';


export const AUDIT_PROBE_IDS = [
    'liveness',
    'token_delta',
    'fingerprint',
] as const;

export type AuditProbeId = (typeof AUDIT_PROBE_IDS)[number];

export type AuditSeverity = 'low' | 'medium' | 'high';
export type AuditVerdict = 'none' | 'low' | 'medium' | 'high' | 'unknown';

export type AuditFinding = {
    probe: AuditProbeId;
    severity: AuditSeverity;
    score: number;
    title: string;
    evidence?: Record<string, unknown>;
    recommendation?: string;
    plain_evidence?: string;
    /** Go 侧 ViewFinding.Status：缺省 = 可判；not_applicable = 未标定/歧义，只作提示（旧报告没有这个键）。 */
    status?: 'not_applicable';
};

export type AuditProbeResult = {
    probe_id: AuditProbeId;
    ok: boolean;
    data?: Record<string, unknown>;
    error?: string;
};

export type AuditProbeError = {
    probe: AuditProbeId;
    error: string;
};

/**
 * 结论的"人话版"。后端给稳定口径，前端只负责排版 —— 否则同一条结论在结果页、
 * 日志详情、通知里会各写一套并慢慢漂移。
 *
 * 注意 caveat：它说明"这个结论不能证明什么"。家族差异很大（Anthropic 有可验证
 * 签名，其它家族没有），所以这句话必须原样展示，不能省略或折叠。
 */
export type AuditPlainVerdict = {
    level: AuditVerdict;
    headline: string;
    meaning: string;
    caveat: string;
    next_step: string;
    confidence?: string;
    summary?: string;
};

/**
 * 结论下面那几行短句（后端算好的「人话要点」）。
 *
 * percent 只有后端给了才展示，前端绝不自己算百分比；tone 未知按 info 处理。
 */
export type AuditHighlight = {
    kind: string;
    text: string;
    tone: 'ok' | 'warn' | 'info';
    /** 后端算好的百分比（0-100）。没有就不显示数字。 */
    percent?: number;
};

/** 一条渠道来源线索：只提示「疑似」，不能证明是官方正品。 */
export type AuditProvenanceHint = {
    platform: string;
            strength: 'strong' | 'medium' | 'weak';
    /** 机器码，翻译映射见 lib/passive-verdict 的 PASSIVE_REASON_LABEL_KEY。 */
    code: string;
    evidence?: string;
};

/** 渠道来源（被动观察汇总）：observed 是看过多少份回复，为 0 时前端不出这张卡。 */
export type AuditProvenance = {
    hints?: AuditProvenanceHint[];
    header_families?: string[];
    observed?: number;
};

export type AuditViewReport = {
    /**
     * 报告种类。历史报告没有这个键（等值于 'audit'），hlwy 基准对照是
     * 'hlwy_compare'：它不参与风险计分，结论放在 baseline_comparison 里。
     *
     * 刻意**可选**：旧报文的读取路径必须原样可用，不能因为多了一个键就要求
     * 所有存量报告重新生成。
     */
    kind?: string;
    /** hlwy 对照结果（见 HlwyBaselineComparison）。非本模式为 undefined。 */
    baseline_comparison?: Record<string, unknown>;
    requested_model: string;
    requested_families?: string[];
    score: number;
    verdict: AuditVerdict;
    findings: AuditFinding[];
    results: AuditProbeResult[];
    errors: AuditProbeError[];
    disclaimer: string;
    plain?: AuditPlainVerdict;
    /** 从模型名推断的主家族（openai/anthropic/qwen...），空表示看不出来。 */
    family?: string;
    /** 结论下方的要点短句（可选；旧报告没有）。 */
    highlights?: AuditHighlight[];
    /** 渠道来源线索（可选；旧报告或样本不足时没有）。 */
    provenance?: AuditProvenance;
};

export type ModelAuditRequest = {
    channel_id: number;
    model: string;
    probes?: AuditProbeId[];
    timeout_seconds?: number;
    /** 可选：带值时把这次手动审计结论先到先得地写回那条日志行（trigger=manual）。 */
    log_id?: number;
};

export type ModelAuditResponse = {
    /** 来自队列结果时的结果行 id（保存分词器基线要用）；同步检测没有。 */
    result_id?: number;
    channel_id: number;
    channel_name: string;
    upstream_model: string;
    endpoint: string;
    duration_ms: number;
    report: AuditViewReport;
    /** 报告自身完成时间（打开历史报告时带上，禁止用墙钟冒充）。 */
    finished_at?: string;
    model?: string;
    preset?: string;
    /**
     * 来源结果行的状态（从「检测记录」打开时带上）。
     *
     * 「能不能存成基准」必须看这个：同样的报告，正常跑完和中断后保留的结果，
     * 可信度完全不同。前端不猜，只用结果行上写着的事实。
     */
    result_status?: string;
};

export type LogAnomalyFinding = {
    code: string;
    severity: 'low' | 'medium';
    channel_id: number;
    channel_name: string;
    model: string;
    title: string;
    evidence?: Record<string, unknown>;
};

export type LogAnomalyPassiveBucket = {
    channel_id: number;
    model: string;
    endpoint: string;
    is_stream: boolean;
    language: string;
    feature_version: string;
    count: number;
    no_profile_count: number;
};

/** 硬事实校验的聚合桶：账目/缓存/分词器口径对不上的地方。 */
export type LogAnomalyProbeBucket = {
    code: string;
    severity: 'low' | 'medium';
    channel_id: number;
    channel_name: string;
    model: string;
    /** 命中条数。 */
    count: number;
    /** 同桶内参与检查的日志条数（分母）。只给命中数会让人误以为全部日志都出问题。 */
    total: number;
    title: string;
};

export type LogAnomalyReport = {
    window_hours: number;
    sample_count: number;
    bucket_count: number;
    findings: LogAnomalyFinding[];
    /** 硬事实校验汇总，与行为类 findings 分开列（两者证据强度不同）。 */
    probe_findings?: LogAnomalyProbeBucket[];
    /** 被动观察摘要的独立汇总（可选）：只读计数，不参与 findings 判定。 */
    passive_observations?: LogAnomalyPassiveBucket[];
    disclaimer: string;
    /** 样本太少：前端必须说"样本不够"，不许说"没异常"。 */
    too_few_samples?: boolean;
};

export type ScheduledAuditResult = {
    channel_id: number;
    channel_name: string;
    model: string;
    trigger: string;
    /** 触发本次检测的那条日志行 ID（0/缺省 = 不是由单条日志触发）。 */
    log_id?: number;
    skipped?: boolean;
    skip_reason?: string;
    duration_ms?: number;
    verdict?: string;
    score?: number;
    finding_count?: number;
    error_count?: number;
};

export type ScheduledAuditSnapshot = {
    last_run_unix: number;
    target_count: number;
    ran_count: number;
    results: ScheduledAuditResult[];
    disclaimer: string;
};

export function useLogAnomalies(enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'log-anomalies'],
        queryFn: async () => apiClient.get<LogAnomalyReport>('/api/v1/model-audit/log-anomalies'),
        enabled,
        staleTime: 30_000,
    });
}

export function useScheduledAudit(enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'scheduled'],
        queryFn: async () => apiClient.get<ScheduledAuditSnapshot>('/api/v1/model-audit/scheduled'),
        enabled,
        staleTime: 30_000,
        // Let a failed read hide stale evidence immediately; the next poll retries.
        retry: false,
        // Read the saved snapshot only; this endpoint never runs upstream probes.
        refetchInterval: 5_000,
        refetchIntervalInBackground: false,
    });
}

/** 运行控制参数：本地交参，不进入网络 body。 */
export type RunModelAuditOptions = {
    signal?: AbortSignal;
};

export type RunModelAuditInput = ModelAuditRequest & RunModelAuditOptions;

export function useRunModelAudit() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: async ({ signal, ...payload }: RunModelAuditInput) => {
            // signal 只作 fetch 的取消信号，绝不打进请求 body。
            return apiClient.post<ModelAuditResponse>('/api/v1/model-audit/run', payload, undefined, { signal });
        },
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ['model-audit'] }),
        onError: (error) => {
            logger.error('模型审计失败:', error);
        },
    });
}

/* ------------------------------------------------------------------ *
 * 批量检测队列：入队、列表、详情、取消
 *
 * 检测会真的打上游并计费，所以它不是"点一下立刻出结果"的同步操作。入队后由
 * 后台串行执行，任务与结果独立落库（不再依附日志行的保留期），随时可以回看。
 * ------------------------------------------------------------------ */
