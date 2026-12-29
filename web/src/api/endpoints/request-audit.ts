import { useMemo } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { parseRequestAuditGuardFields, withRequestAuditGuardFields, type RequestAuditGuardFields } from './request-audit-guard';
import { useSettingList } from './setting';
import { auditIds, auditPlanChannels, hasReachableRuleTarget, publicIncludes, readRulePolicy, rulePolicyError, type RequestAuditRulePolicy } from './request-audit-rule-policy';
export type { RequestAuditRulePolicy, RequestAuditRuleTargets } from './request-audit-rule-policy';

import { DECISION_BASE_KEY, parseDecisionBase } from './decision-base';
import type { AuditStageMode, AuditStageConfig, DecisionStageConfig, OpenAIGrayZone, AuditBlocksByStage, AuditRuleHitStat, AuditCloudUsage, PurgeDecisionCacheResponse } from './request-audit-contract';

const stageMode = (mode: unknown): AuditStageMode => mode === 'off' || mode === 'observe' ? mode : 'block';

/** 设置键：与 internal/model/setting.go 的 SettingKeyRequestAudit 一致。 */
export const REQUEST_AUDIT_SETTING_KEY = 'request_audit';

/** 规则阈值默认值：与 requestaudit.Rule.UnmarshalJSON 的默认 0.8 一致。 */
export const DEFAULT_REQUEST_AUDIT_THRESHOLD = 0.8;

/** 仅作示例，不是默认兜底。 */
export const REQUEST_AUDIT_FIXED_MODEL = 'gpt-6-luna';

/** 拦截记录原文（sample_text）默认保留天数：与后端 requestaudit.DefaultTextRetentionDays 一致。 */
export const DEFAULT_TEXT_RETENTION_DAYS = 30;

/** 拦截记录整行默认保留天数：与后端 requestaudit.DefaultRowRetentionDays 一致。 */
export const DEFAULT_ROW_RETENTION_DAYS = 180;

export type RequestAuditAction = 'block' | 'warn';

/** 一条审查规则：字段与 internal/relay/requestaudit.Rule 的 JSON tag 逐字对齐。 */
export type RequestAuditRule = RequestAuditRulePolicy & {
    id: string;
    name: string;
    enabled: boolean;
    instructions: string;
    action: RequestAuditAction;
    threshold: number;
    /** 本地字面词条（next-1130-3，可缺省）：填了先在本地做字面匹配，不等决策模型。 */
    literals?: string[];
    always_review?: boolean;
    review_tool_intent?: boolean;
};

/** OpenAI 审查方法块（next-1130-3）：渠道+模型必选无默认，无独立凭据。 */
export type RequestAuditOpenAI = AuditStageConfig & {
    gray?: OpenAIGrayZone;
    channel_id: number;
    model: string;
    /** 按类别阈值（可缺省）：写了的类别 score >= threshold 命中；没写的走 API 类别标记。 */
    category_thresholds?: Record<string, number>;
};

/** 图片输入实际参与打分的 6 个类别（OpenAI omni-moderation 文档：图片只按 自伤×3/色情/暴力/暴力·血腥 这组类目打分）。 */
export const OPENAI_IMAGE_CATEGORIES: string[] = ['self-harm', 'self-harm/instructions', 'self-harm/intent', 'sexual', 'violence', 'violence/graphic'];

export const OPENAI_MODERATION_CATEGORIES = [
    'harassment', 'harassment/threatening',
    'hate', 'hate/threatening',
    'illicit', 'illicit/violent',
    'self-harm', 'self-harm/instructions', 'self-harm/intent',
    'sexual', 'sexual/minors',
    'violence', 'violence/graphic',
] as const;

/** 方案内渠道组合（plan_id + channel_id）：同一渠道在不同方案下可分别选，两个 ID 都必须正整数。 */
export type RequestAuditPlanChannel = { plan_id: number; channel_id: number };

/** 整份审查配置。threshold 只作「新建规则预填」（纯前端，不写进后端判定）；channel_id/model 必选（14:21）。 */
export type RequestAuditConfig = RequestAuditGuardFields & {
    local?: AuditStageConfig;
    decision?: DecisionStageConfig;
    enabled: boolean;
    channel_id: number;
    rules: RequestAuditRule[];
    /** 决策模型：必选，空 = 未选齐（后端拒启用、relay 不审，无默认兜底）。 */
    model: string;
    /** 新建规则的预填阈值（纯前端 UX，后端不读这个键）。 */
    threshold: number;
    /** 审查范围：off 关闭 / global 全局 / channels 指定目标（缺省按 off，与后端同口径）。 */
    scope: 'off' | 'global' | 'channels';
    /** 范围=channels 时「包含」的三组目标：整方案 / 整渠道 / 方案内渠道（后端取并集）。 */
    channel_ids: number[];
    plan_ids: number[];
    plan_channels: RequestAuditPlanChannel[];
    /** 「排除」永远优先：同一项既在包含又在排除里时按排除处理（不审）。 */
    exclude_plan_ids: number[];
    exclude_channel_ids: number[];
    exclude_plan_channels: RequestAuditPlanChannel[];
    /** OpenAI 审查方法块：null/缺省 = 此方法关闭。 */
    openai: RequestAuditOpenAI | null;
    /**
     * 拦截记录原文保留天数（可缺省）：对应后端 Config.TextRetentionDays。
     * 0/缺省/非法值 = 用默认 30 天（后端 clamp 口径）；页面没有输入框，但要原样带回。
     */
    text_retention_days?: number;
    /**
     * 拦截记录整行保留天数（可缺省）：对应后端 Config.RowRetentionDays。
     * 0/缺省/非法值 = 用默认 180 天；同样只做原样带回，不在前端改写。
     */
    row_retention_days?: number;
};

export function blankRequestAuditRule(index = 1, prefillThreshold = DEFAULT_REQUEST_AUDIT_THRESHOLD): RequestAuditRule {
    return {
        id: `r${index}`,
        name: '',
        enabled: true,
        instructions: '',
        action: 'block',
        // 预填阈值来自决策设置卡的「新建规则预填阈值」，用户 11-28 14:18。
        threshold: prefillThreshold > 0 ? prefillThreshold : DEFAULT_REQUEST_AUDIT_THRESHOLD,
    };
}

export function blankRequestAuditConfig(): RequestAuditConfig {
    return {
        enabled: false, channel_id: 0, rules: [], model: '', threshold: 0, scope: 'off', decision: { mode: 'block', trigger: 'escalate' },
        channel_ids: [], plan_ids: [], plan_channels: [],
        exclude_plan_ids: [], exclude_channel_ids: [], exclude_plan_channels: [], openai: null,
    };
}

function finiteOr(value: unknown, fallback: number): number {
    const n = typeof value === 'number' ? value : Number(value);
    return Number.isFinite(n) ? n : fallback;
}


function positiveIntegerOrUndefined(value: unknown): number | undefined {
    return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined;
}



/** 旧值 custom 归一成 channels（历史版本写过这个值）；空/不认识的按 off（与后端「空=off」同口径），大小写与空白容错。 */
function normalizeScope(value: unknown): RequestAuditConfig['scope'] {
    const scope = typeof value === 'string' ? value.trim().toLowerCase() : '';
    if (scope === 'global' || scope === 'channels') return scope;
    return scope === 'custom' ? 'channels' : 'off';
}

/** 规则里 action 只认 block / warn，其它值按后端默认（block）读，避免脏数据让整页崩。 */
function normalizeAction(value: unknown): RequestAuditAction {
    return value === 'warn' ? 'warn' : 'block';
}

function parseRule(item: unknown, index: number): RequestAuditRule {
    const rule = (item && typeof item === 'object' ? item : {}) as Record<string, unknown>;
    return {
        ...readRulePolicy(rule, `rules[${index}]`),
        id: typeof rule.id === 'string' ? rule.id : '',
        name: typeof rule.name === 'string' ? rule.name : '',
        // Rule.UnmarshalJSON 的默认是 enabled=true：字段缺省时算启用。
        enabled: rule.enabled !== false,
        instructions: typeof rule.instructions === 'string' ? rule.instructions : '',
        action: normalizeAction(rule.action), always_review: rule.always_review === true,
        ...(rule.review_tool_intent === true ? { review_tool_intent: true } : {}),
        threshold: finiteOr(rule.threshold, DEFAULT_REQUEST_AUDIT_THRESHOLD) || DEFAULT_REQUEST_AUDIT_THRESHOLD,
        literals: Array.isArray(rule.literals) ? rule.literals.filter((x): x is string => typeof x === 'string' && x.trim() !== '') : undefined,
    };
}

/** 解析设置值：空串 = 全关（后端同口径）；坏 JSON 也要能把页面画出来，所以带 error 一起返回而不是白屏。 */
export function parseRequestAuditConfig(raw: string): { config: RequestAuditConfig; error: string | null } {
    const blank = blankRequestAuditConfig();
    if (!raw || !raw.trim()) return { config: blank, error: null };
    let parsed: unknown;
    try {
        parsed = JSON.parse(raw);
    } catch (error) {
        return { config: blank, error: (error as Error | null)?.message ?? 'invalid JSON' };
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        return { config: blank, error: 'not an object' };
    }
    const record = parsed as Record<string, unknown>;
    let rules: RequestAuditRule[];
    try {
        rules = (Array.isArray(record.rules) ? record.rules : []).map(parseRule);
    } catch (error) {
        return { config: blank, error: (error as Error).message };
    }
    const rawOpenAI = (record.openai && typeof record.openai === 'object' ? record.openai : null) as Record<string, unknown> | null;
    let openai: RequestAuditOpenAI | null = null;
    if (rawOpenAI) {
        const rawThresholds = (rawOpenAI.category_thresholds && typeof rawOpenAI.category_thresholds === 'object' ? rawOpenAI.category_thresholds : {}) as Record<string, unknown>;
        const thresholds: Record<string, number> = {};
        for (const [category, value] of Object.entries(rawThresholds)) {
            const n = finiteOr(value, 0);
            if (n > 0) thresholds[category] = n;
        }
        const gray = rawOpenAI.gray as Partial<OpenAIGrayZone> | undefined;
        openai = {
            mode: stageMode(rawOpenAI.mode),
            gray: gray ? { low: finiteOr(gray.low, 0.3), high: finiteOr(gray.high, 0.75) } : undefined,
            channel_id: finiteOr(rawOpenAI.channel_id, 0),
            model: typeof rawOpenAI.model === 'string' ? rawOpenAI.model : '',
            category_thresholds: thresholds,
        };
    }
    const { local, decision } = record as Pick<RequestAuditConfig, 'local' | 'decision'>;
    return {
        config: {
            local: { mode: stageMode(local?.mode) },
            decision: { mode: stageMode(decision?.mode), trigger: decision?.trigger === 'escalate' ? 'escalate' : 'always' },
            ...parseRequestAuditGuardFields(record),
            enabled: record.enabled === true,
            channel_id: finiteOr(record.channel_id, 0),
            rules,
            model: typeof record.model === 'string' ? record.model : '',
            threshold: finiteOr(record.threshold, 0),
            scope: normalizeScope(record.scope),
            channel_ids: auditIds(record.channel_ids),
            plan_ids: auditIds(record.plan_ids),
            plan_channels: auditPlanChannels(record.plan_channels),
            exclude_plan_ids: auditIds(record.exclude_plan_ids),
            exclude_channel_ids: auditIds(record.exclude_channel_ids),
            exclude_plan_channels: auditPlanChannels(record.exclude_plan_channels),
            openai,
            // 保留策略只做「原样带回」：正整数才留，0/负/小数/非数字当缺省（不编值、不写回）。
            text_retention_days: positiveIntegerOrUndefined(record.text_retention_days),
            row_retention_days: positiveIntegerOrUndefined(record.row_retention_days),
        },
        error: null,
    };
}

/** 生效的保留天数：缺省/非法值按后端默认 30/180 天（与 requestaudit.Config 两个取值方法同口径）。 */
export function effectiveRetentionDays(config: Pick<RequestAuditConfig, 'text_retention_days' | 'row_retention_days'>): { text: number; row: number } {
    return {
        text: positiveIntegerOrUndefined(config.text_retention_days) ?? DEFAULT_TEXT_RETENTION_DAYS,
        row: positiveIntegerOrUndefined(config.row_retention_days) ?? DEFAULT_ROW_RETENTION_DAYS,
    };
}

/** 存回设置里：只写约定的键，顺序固定，方便人肉看 diff。 */
export function serializeRequestAuditConfig(config: RequestAuditConfig, sharedBase = false): string {
    // 保留策略只在「有正整数」时才写：页面没有这两个输入框，原样带回即可（不写 undefined/0）。
    const textRetentionDays = positiveIntegerOrUndefined(config.text_retention_days);
    const rowRetentionDays = positiveIntegerOrUndefined(config.row_retention_days);
    return JSON.stringify(withRequestAuditGuardFields({
        enabled: config.enabled,
        ...(!sharedBase ? { channel_id: config.channel_id, model: config.model } : {}),
        local: config.local, decision: config.decision,
        ...(textRetentionDays !== undefined ? { text_retention_days: textRetentionDays } : {}),
        ...(rowRetentionDays !== undefined ? { row_retention_days: rowRetentionDays } : {}),
        threshold: config.threshold,
        scope: config.scope,
        channel_ids: auditIds(config.channel_ids),
        plan_ids: auditIds(config.plan_ids),
        plan_channels: auditPlanChannels(config.plan_channels),
        exclude_plan_ids: auditIds(config.exclude_plan_ids),
        exclude_channel_ids: auditIds(config.exclude_channel_ids),
        exclude_plan_channels: auditPlanChannels(config.exclude_plan_channels),
        ...(config.openai ? {
            openai: {
                channel_id: config.openai.channel_id,
                model: config.openai.model, mode: config.openai.mode, gray: config.openai.gray,
                ...(config.openai.category_thresholds && Object.keys(config.openai.category_thresholds).length > 0
                    ? { category_thresholds: config.openai.category_thresholds }
                    : {}),
            },
        } : {}),
        rules: config.rules.map((rule, index) => ({
            ...readRulePolicy(rule, `rules[${index}]`),
            id: rule.id.trim(),
            name: rule.name.trim(),
            enabled: rule.enabled,
            instructions: rule.instructions,
            action: rule.action, always_review: rule.always_review || undefined,
            ...(rule.review_tool_intent === true ? { review_tool_intent: true } : {}),
            threshold: rule.threshold,
            ...(rule.literals && rule.literals.length > 0 ? { literals: rule.literals } : {}),
        })),
    }, config));
}

/** 规则表 / 弹窗里显示的动作与阈值。 */
export type RequestAuditRuleProblem = 'needId' | 'dupId' | 'needInstructions' | 'badThreshold' | 'needInstructionsOrLiterals';

/**
 * 保存前校验，口径同后端 ParseConfig。返回问题代码（页面翻译成白话），null = 可以保存。
 * `others` 是除这一条以外的规则：id 只是「和别的规则撞上」才算重复，改名不算。
 */
export function requestAuditRuleProblem(rule: RequestAuditRule, others: RequestAuditRule[]): RequestAuditRuleProblem | null {
    const id = rule.id.trim();
    if (!id) return 'needId';
    if (others.some((other) => other.id.trim() === id)) return 'dupId';
    // 两种写法至少一种（next-1130-3）：自然语言 instructions 或字面词条 literals。
    if (!rule.instructions.trim() && !(rule.literals && rule.literals.some((x) => x.trim()))) return 'needInstructionsOrLiterals';
    if (!(rule.threshold > 0 && rule.threshold <= 1)) return 'badThreshold';
    return null;
}


export function ruleHasUsableLiterals(rule: RequestAuditRule): boolean {
    return rule.enabled && (rule.literals ?? []).some((literal) => literal.trim() !== '');
}

type RequestAuditMethodReadiness = {
    /** 决策模型：渠道 + 模型都填齐。 */
    decisions: boolean;
    /** OpenAI 审查：渠道 + 模型都选齐（块存在才算）。 */
    openai: boolean;
    /** 本地规则：至少一条启用规则带可用字面词条（不依赖决策模型）。 */
    local: boolean;
};

/** 三种审查方法各自的「可用」判定；启用总开关前至少要有一种为 true。 */
export function requestAuditMethods(config: RequestAuditConfig): RequestAuditMethodReadiness {
    return {
        decisions: config.decision?.mode !== 'off' && config.channel_id > 0 && config.model.trim() !== '',
        openai: Boolean(config.openai?.mode !== 'off' && config.openai && config.openai.channel_id > 0 && (config.openai.model ?? '').trim() !== ''),
        local: config.local?.mode !== 'off' && config.rules.some(ruleHasUsableLiterals),
    };
}

/** 与 requestAuditMethods 的差别只在决策：渠道/模型齐了但没有「启用 + 说明非空」的规则时不会发 /v1/decisions，不算可运行。 */
export function requestAuditRunnable(config: RequestAuditConfig): RequestAuditMethodReadiness {
    const methods = requestAuditMethods(config);
    const hasInstructionRule = (config.rules ?? []).some((rule) => rule.enabled && rule.instructions.trim() !== '');
    return { ...methods, decisions: methods.decisions && hasInstructionRule };
}

/** 真正生效（只看已保存的配置）：启用 + 范围非 off + （指定目标）包含非空 + 至少一种可运行方法。 */
export function requestAuditEffective(config: RequestAuditConfig): boolean {
    if (!config.enabled || config.scope === 'off' || rulePolicyError(config.rules)) return false;
    const common = config.scope === 'global' || publicIncludes(config, true);
    const rules = config.rules.filter((rule) => rule.targets ? hasReachableRuleTarget(rule.targets, config) : common);
    const runnable = requestAuditRunnable({ ...config, rules });
    // 已启用、可达的规则对象也授权通用 OpenAI 前置，不把公共规则带出公共范围。
    const targetScope = rules.some((rule) => rule.enabled && rule.targets !== undefined);
    return runnable.decisions || runnable.local || ((common || targetScope) && runnable.openai);
}


export type RequestAuditSaveIssue = 'decisionsIncomplete' | 'openaiIncomplete' | 'noMethod' | 'scopeOff' | 'scopeEmpty' | 'invalidRulePolicy' | null;

/** 指定范围可以只有启用规则的有效 targets；它们不是公共包含，不写入顶层范围。 */
export function requestAuditScopeIncludes(config: RequestAuditConfig): boolean {
    return publicIncludes(config, false) || config.rules.some((rule) => rule.enabled && rule.targets !== undefined && !rulePolicyError([rule]));
}

export function requestAuditSaveIssue(config: RequestAuditConfig): RequestAuditSaveIssue {
    // 即使总开关关闭也不能把畸形的定向策略归一成公共规则；其余字段仍允许先配后开。
    if (rulePolicyError(config.rules)) return 'invalidRulePolicy';
    if (!config.enabled) return null;
    const hasChannel = config.channel_id > 0;
    const hasModel = config.model.trim() !== '';
    // 半填是坏配置：只有渠道或只有模型都不算「决策方法可用」，也不允许静默保存。
    if (config.decision?.mode !== 'off' && hasChannel !== hasModel) return 'decisionsIncomplete';
    if (config.openai && config.openai.mode !== 'off' && (config.openai.channel_id <= 0 || (config.openai.model ?? '').trim() === '')) return 'openaiIncomplete';
    const scoped = config.scope === 'channels' && !publicIncludes(config, false) && config.rules.some((rule) => rule.targets !== undefined);
    const methods = requestAuditMethods(scoped ? { ...config, rules: config.rules.filter((rule) => rule.targets !== undefined) } : config);
    if (!(methods.decisions || methods.openai || methods.local)) return 'noMethod';
    // 范围也得说清楚：启用 + 范围关着 / 「包含」是空 = 一笔都不审，不能当成保存成功。
    if (config.scope === 'off') return 'scopeOff';
    return config.scope === 'channels' && !requestAuditScopeIncludes(config) ? 'scopeEmpty' : null;
}


export function requestAuditDecisionNeedsRule(config: RequestAuditConfig): boolean {
    const ready = config.enabled && config.decision?.mode !== 'off' && config.channel_id > 0 && config.model.trim() !== '';
    return ready && !(config.rules ?? []).some((rule) => rule.enabled && rule.instructions.trim() !== '');
}

/** 读 request_audit 设置：整份配置 + 解析错误 + 加载态。 */
export function useRequestAuditSetting() {
    const { data: settings = [], isLoading, refetch } = useSettingList();
    const raw = useMemo(
        () => settings.find((setting) => setting.key === REQUEST_AUDIT_SETTING_KEY)?.value ?? '',
        [settings],
    );
    const parsed = useMemo(() => parseRequestAuditConfig(raw), [raw]);
    const auditRevision = settings.find((item) => item.key === REQUEST_AUDIT_SETTING_KEY)?.revision;
    const decision = settings.find((item) => item.key === DECISION_BASE_KEY);
    const baseRevision = decision?.revision;
    const baseRaw = decision?.value.trim() ?? '';
    const base = parseDecisionBase(baseRaw);
    const config = baseRaw ? { ...parsed.config, channel_id: base.channel_id, model: base.model } : parsed.config;
    return { raw, baseRaw, auditRevision, baseRevision, config, error: parsed.error, isLoading, refetch };
}

// 审查记录与费用仅管理员可查。政策事件不算审查调用，不能把它的空 method 当成决策。
export type RequestAuditPolicyEvent = 'initial_rejection' | 'replay_blocked' | 'admin_release';

/** 一条审查记录（字段与 request_audit_records 表的 JSON tag 逐字对齐）。 */
export type RequestAuditRecord = {
    id: number;
    /** RFC3339（Go time.Time 序列化）。 */
    created_at: string;
    api_key_id: number;
    channel_id: number;
    audit_model: string;
    duration_ms: number;
    called: boolean;
    dispatch_count?: number;
    cache_hit?: boolean;
    usage_state?: 'reported' | 'estimated' | 'missing' | 'partial' | 'none';
    missing_usage_calls?: number;
    input_tokens: number;
    output_tokens?: number;
    cost?: number;
    relay_log_id?: number;
    verdict: 'observe' | 'pass' | 'block' | 'warn' | 'unaudited' | 'released';
    /** 审查方法：local / reply_local / openai / decisions；旧行为空 = decisions。policy 事件行没有这一层。 */
    method?: string;
    /** OpenAI 命中类别（逗号串）。 */
    categories?: string;
    rules_hit?: string;
    max_score?: number;
    cost_state?: string;
    reason?: string;
    /** 取样原文：只在拦截（block）时落库，其它结论为空。 */
    sample_text?: string;
    /** 政策拒绝事件：只有 initial_rejection / replay_blocked / admin_release 三类行才有。 */
    user_id?: number;
    policy_event?: RequestAuditPolicyEvent;
    /** 拦截代 ID：管理员按它单条解除，重发记录沿用同一代（同 ID、同失效时间）。 */
    policy_block_id?: string;
    /** 这一代的失效时间（首次明确拒绝 + 10 分钟，本地命中不续期）。 */
    expires_at?: string;
    policy_category?: string;
};

/** 拦截记录分页返回（与后端 requestAuditRecordListResponse 一致）。 */
export type RequestAuditRecordPage = { total: number; items: RequestAuditRecord[] };

/** 一页多少条：与后端默认值一致。 */
export const REQUEST_AUDIT_RECORD_PAGE_SIZE = 20;

/** 同一组筛选条件用于请求与缓存键，切换筛选时不串页。 */
export function useRequestAuditRecords(
    page = 1, pageSize = REQUEST_AUDIT_RECORD_PAGE_SIZE, { method = '', verdict = '', relay_log_id }: { method?: string; verdict?: string; relay_log_id?: number } = {},
) {
    const safePage = page >= 1 ? Math.floor(page) : 1;
    const safePageSize = pageSize >= 1 ? Math.floor(pageSize) : REQUEST_AUDIT_RECORD_PAGE_SIZE;
    const params = new URLSearchParams({ page: String(safePage), page_size: String(safePageSize) });
    if (relay_log_id) params.set('relay_log_id', String(relay_log_id));
    if (method) params.set('method', method);
    if (verdict) params.set('verdict', verdict);
    return useQuery({
        queryKey: ['request-audit', 'records', safePage, safePageSize, method, verdict, relay_log_id],
        queryFn: () => apiClient.get<RequestAuditRecordPage>(`/api/v1/request-audit/records?${params}`),
    });
}

/** 解除一条重发拦截的返回（DELETE /api/v1/request-audit/policy-blocks/:id）。 */
export type RequestAuditPolicyBlockRelease = {
    policy_block_id: string;
    /** false = 这一代已经过期/被解除/ID 不认识：接口幂等成功，不是错误。 */
    released: boolean;
};

export function purgeDecisionCache() {
    return apiClient.delete<PurgeDecisionCacheResponse>('/api/v1/request-audit/decision-cache');
}
export function useReleaseRequestAuditPolicyBlock() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (blockID: string) => apiClient.delete<RequestAuditPolicyBlockRelease>(
            `/api/v1/request-audit/policy-blocks/${encodeURIComponent(blockID)}`,
        ),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['request-audit', 'records'] });
        },
    });
}

// GET /api/v1/request-audit/cost?days=N · 平台自担，单位美元。
export type RequestAuditCostDay = {
    date: string;
    openai_calls: number;
    decisions_calls: number;
    local_runs: number;
    config_incomplete: number;
    blocked: number;
    warned: number;
    calls: number;
    input_tokens: number;
    output_tokens: number;
    cost: number;
    decisions_cost?: number;
    reply_guard_blocks?: number;
    unpriced_calls: number;
    estimated_calls: number;
};

export function useRequestAuditCost(days = 7) {
    return useQuery({
        queryKey: ['request-audit', 'cost', days],
        queryFn: () => apiClient.get<{ rows: RequestAuditCostDay[]; cloud?: AuditCloudUsage[]; blocks_by_stage?: AuditBlocksByStage; rule_hits?: AuditRuleHitStat[] }>(`/api/v1/request-audit/cost?days=${days}`),
    });
}
