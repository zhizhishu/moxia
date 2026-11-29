import { useMemo } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { APIKey, UpdateAPIKeyRequest } from './apikey';
import { useSettingList } from './setting';

// 发上游前风控审查（request_audit 设置）的前端形状。
// 设置值是一段 JSON，后端 internal/relay/requestaudit.Config 只认 enabled / channel_id / model / rules，
// 校验口径在 ParseConfig（规则 id 唯一非空、instructions 非空、action ∈ {block,warn}、threshold ∈ (0,1]），
// 这里逐条照抄，前端只做输入辅助与早失败提示，最终判官仍是后端 Validate。
//
// 注意（口径差，落地时别假装已经生效）：
//   - model 已接线（next-1129 第 5 件）：Config 有 model 字段，relay 用它打 decisions；
//     留空 = 默认 gpt-6-luna（旧行为）；
//   - 没有「默认阈值」（阈值只存在每条规则上）和「每天上限」字段。
// threshold（预填用途）写进同一个 JSON。多出来的键后端 Unmarshal 时忽略、
// 设置值本身原样保存，所以不会报错也不会生效——等后端加字段就能直接用，页面上一句话说明这个状态。

/** 设置键：与 internal/model/setting.go 的 SettingKeyRequestAudit 一致。 */
export const REQUEST_AUDIT_SETTING_KEY = 'request_audit';

/** 规则阈值默认值：与 requestaudit.Rule.UnmarshalJSON 的默认 0.8 一致。 */
export const DEFAULT_REQUEST_AUDIT_THRESHOLD = 0.8;

/** 决策模型的默认值：设置里 model 留空时 relay 用的就是它（旧行为）。 */
export const REQUEST_AUDIT_FIXED_MODEL = 'gpt-6-luna';

export type RequestAuditAction = 'block' | 'warn';

/** 一条审查规则：字段与 internal/relay/requestaudit.Rule 的 JSON tag 逐字对齐。 */
export type RequestAuditRule = {
    id: string;
    name: string;
    enabled: boolean;
    instructions: string;
    action: RequestAuditAction;
    threshold: number;
};

/** 整份审查配置。threshold 只作「新建规则预填」（纯前端，不写进后端判定）；channel_id/model 必选（14:21）。 */
export type RequestAuditConfig = {
    enabled: boolean;
    channel_id: number;
    rules: RequestAuditRule[];
    /** 决策模型：必选，空 = 未选齐（后端拒启用、relay 不审，无默认兜底）。 */
    model: string;
    /** 新建规则的预填阈值（纯前端 UX，后端不读这个键）。 */
    threshold: number;
    /** 审查范围：off 关闭 / global 全局 / channels 指定渠道（缺省按 off，与后端同口径）。 */
    scope: 'off' | 'global' | 'channels';
    /** 范围=channels 时要审的业务渠道 ID。 */
    channel_ids: number[];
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
    return { enabled: false, channel_id: 0, rules: [], model: '', threshold: 0, scope: 'off', channel_ids: [] };
}

function finiteOr(value: unknown, fallback: number): number {
    const n = typeof value === 'number' ? value : Number(value);
    return Number.isFinite(n) ? n : fallback;
}

/** 规则里 action 只认 block / warn，其它值按后端默认（block）读，避免脏数据让整页崩。 */
function normalizeAction(value: unknown): RequestAuditAction {
    return value === 'warn' ? 'warn' : 'block';
}

/**
 * 解析设置值。空串 = 全关（后端 ParseConfig 同口径）；坏 JSON 也要能把页面画出来，
 * 所以带上 error 一起返回，页面据此提示「设置值不是合法 JSON」而不是白屏。
 */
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
    const rawRules = Array.isArray(record.rules) ? record.rules : [];
    const rules: RequestAuditRule[] = rawRules.map((item, index) => {
        const rule = (item && typeof item === 'object' ? item : {}) as Record<string, unknown>;
        return {
            id: typeof rule.id === 'string' ? rule.id : '',
            name: typeof rule.name === 'string' ? rule.name : '',
            // Rule.UnmarshalJSON 的默认是 enabled=true：字段缺省时算启用。
            enabled: rule.enabled !== false,
            instructions: typeof rule.instructions === 'string' ? rule.instructions : '',
            action: normalizeAction(rule.action),
            threshold: finiteOr(rule.threshold, DEFAULT_REQUEST_AUDIT_THRESHOLD) || DEFAULT_REQUEST_AUDIT_THRESHOLD,
        };
    });
    return {
        config: {
            enabled: record.enabled === true,
            channel_id: finiteOr(record.channel_id, 0),
            rules,
            model: typeof record.model === 'string' ? record.model : '',
            threshold: finiteOr(record.threshold, 0),
            scope: record.scope === 'global' || record.scope === 'channels' ? record.scope : 'off',
            channel_ids: Array.isArray(record.channel_ids) ? record.channel_ids.filter((id): id is number => typeof id === 'number' && id > 0) : [],
        },
        error: null,
    };
}

/** 存回设置里：只写约定的键，顺序固定，方便人肉看 diff。 */
export function serializeRequestAuditConfig(config: RequestAuditConfig): string {
    return JSON.stringify({
        enabled: config.enabled,
        channel_id: config.channel_id,
        model: config.model,
        threshold: config.threshold,
        scope: config.scope,
        channel_ids: config.channel_ids,
        rules: config.rules.map((rule) => ({
            id: rule.id.trim(),
            name: rule.name.trim(),
            enabled: rule.enabled,
            instructions: rule.instructions,
            action: rule.action,
            threshold: rule.threshold,
        })),
    });
}

/** 规则表 / 弹窗里显示的动作与阈值。 */
export type RequestAuditRuleProblem = 'needId' | 'dupId' | 'needInstructions' | 'badThreshold';

/**
 * 保存前校验，口径同后端 ParseConfig。返回问题代码（页面翻译成白话），null = 可以保存。
 * `others` 是除这一条以外的规则：id 只是「和别的规则撞上」才算重复，改名不算。
 */
export function requestAuditRuleProblem(rule: RequestAuditRule, others: RequestAuditRule[]): RequestAuditRuleProblem | null {
    const id = rule.id.trim();
    if (!id) return 'needId';
    if (others.some((other) => other.id.trim() === id)) return 'dupId';
    if (!rule.instructions.trim()) return 'needInstructions';
    if (!(rule.threshold > 0 && rule.threshold <= 1)) return 'badThreshold';
    return null;
}

/** 读 request_audit 设置：整份配置 + 解析错误 + 加载态。 */
export function useRequestAuditSetting() {
    const { data: settings = [], isLoading } = useSettingList();
    const raw = useMemo(
        () => settings.find((setting) => setting.key === REQUEST_AUDIT_SETTING_KEY)?.value ?? '',
        [settings],
    );
    const parsed = useMemo(() => parseRequestAuditConfig(raw), [raw]);
    return { raw, config: parsed.config, error: parsed.error, isLoading };
}

/** 只改审查开关 / 阈值，其它字段按原值回传。 */
export type APIKeyAuditPatch = { request_audit?: boolean; request_audit_threshold?: number };

/**
 * POST /api/v1/apikey/update 要整行体（后端 model.APIKey 直接 Save，没发的字段会被清零），
 * 所以按列表里的原值拼一份完整 body；不带 access_plan_ids —— 后端只在带了方案时才动方案，
 * 这里改审查不该顺手重写别人的方案。
 */
export function apiKeyAuditBody(key: APIKey, patch: APIKeyAuditPatch): UpdateAPIKeyRequest {
    return {
        id: key.id,
        name: key.name,
        user_id: key.user_id,
        enabled: key.enabled,
        expire_at: key.expire_at ?? 0,
        max_cost: key.max_cost ?? 0,
        supported_models: key.supported_models ?? '',
        endpoint_families: key.endpoint_families ?? null,
        request_audit: patch.request_audit ?? key.request_audit ?? false,
        request_audit_threshold: patch.request_audit_threshold ?? key.request_audit_threshold ?? 0,
    };
}

// ── 拦截记录：接口已接线（next-1129 第 5 件补完）──
//
//   GET /api/v1/request-audit/records?page=1&page_size=20[&api_key_id=12]
//   resp : { total: number; items: RequestAuditRecord[] }
//   权限：管理员（Auth + AdminOnly）。page 从 1 起、page_size 默认 20 / 上限 100，
//   按 created_at 倒序；item 字段就是 internal/model/request_audit_record.go 的 JSON tag：
//       id / created_at / api_key_id / channel_id / audit_model / duration_ms / called /
//       input_tokens / verdict(pass|block|unaudited) / rules_hit(逗号串) / max_score /
//       cost_state / reason / sample_text(只在拦截时存)。
//
// 审查费用（统计卡 + 按天表）仍然没有聚合接口，页面保留空态：
//   GET /api/v1/request-audit/cost?days=7&group_by=day|key
//       resp : { cards: { calls, input_tokens, output_tokens, cost, blocked, warned },
//                rows: [{ date? | api_key_id?, calls, input_tokens, output_tokens, cost, blocked, warned }] }

/**
 * 政策拒绝事件的类型（next-1130 第 2 件）：上游第一次明确拒绝 / 同样的内容又被本地
 * 拦下 / 管理员按代 ID 解除。与 internal/model/request_audit_record.go 的
 * PolicyEvent* 常量逐字对齐。
 */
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
    input_tokens: number;
    verdict: 'pass' | 'block' | 'unaudited' | 'released';
    rules_hit?: string;
    max_score?: number;
    cost_state?: string;
    reason?: string;
    /** 取样原文：只在拦截（block）时落库，其它结论为空。 */
    sample_text?: string;
    /** 政策拒绝事件（next-1130 第 2 件）：只有 initial_rejection / replay_blocked /
     *  admin_release 三类记录才有；旧的审查记录没有这组字段。 */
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

/**
 * 拦截记录列表（管理员）。键里带 page/pageSize，翻页就是换缓存键。
 * 不轮询：这是事后查账用的表，不需要秒级新鲜。
 */
export function useRequestAuditRecords(page = 1, pageSize = REQUEST_AUDIT_RECORD_PAGE_SIZE) {
    const safePage = page >= 1 ? Math.floor(page) : 1;
    const safePageSize = pageSize >= 1 ? Math.floor(pageSize) : REQUEST_AUDIT_RECORD_PAGE_SIZE;
    return useQuery({
        queryKey: ['request-audit', 'records', safePage, safePageSize],
        queryFn: () =>
            apiClient.get<RequestAuditRecordPage>(
                `/api/v1/request-audit/records?page=${safePage}&page_size=${safePageSize}`,
            ),
    });
}

/** 审查费用卡（按天 / 按 Key 两个视角共用同一个形状；接口未接线）。 */
export type RequestAuditCost = {
    calls: number;
    input_tokens: number;
    output_tokens: number;
    cost: number;
    blocked: number;
    warned: number;
};

/** 解除一条重发拦截的返回（DELETE /api/v1/request-audit/policy-blocks/:id）。 */
export type RequestAuditPolicyBlockRelease = {
    policy_block_id: string;
    /** false = 这一代已经过期/被解除/ID 不认识：接口幂等成功，不是错误。 */
    released: boolean;
};

/**
 * 管理员单条解除一条重发拦截（next-1130 第 2 件）。
 *
 * 按**代 ID**解除：只解掉当前那一代，旧记录里的 ID 点了解不掉同指纹的新一代；
 * 已过期/已解除重复调用按幂等成功处理（released=false）。解除后同样的内容可以再让
 * 上游判一次。成功后刷新拦截记录列表（解除动作本身会落一条 admin_release 记录）。
 */
export function useReleaseRequestAuditPolicyBlock() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (blockID: string) =>
            apiClient.delete<RequestAuditPolicyBlockRelease>(
                `/api/v1/request-audit/policy-blocks/${encodeURIComponent(blockID)}`,
            ),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['request-audit', 'records'] });
        },
    });
}
