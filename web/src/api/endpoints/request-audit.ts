import { useMemo } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { useSettingList } from './setting';

// 发上游前风控审查（request_audit 设置）的前端形状。
// 设置值是一段 JSON，后端 internal/relay/requestaudit.Config 只认 enabled / channel_id / model / rules，
// 校验口径在 ParseConfig（规则 id 唯一非空、instructions 非空、action ∈ {block,warn}、threshold ∈ (0,1]），
// 这里逐条照抄，前端只做输入辅助与早失败提示，最终判官仍是后端 Validate。
//
// 注意（口径差，落地时别假装已经生效）：
//   - model 已接线（next-1129 第 5 件）：Config 有 model 字段，relay 用它打 decisions；
//     留空 = 未选齐，relay 直接按「未审查」处理（无默认兜底，见 requestaudit/upstream.go）。
//     gpt-6-luna 只是历史生产里用过的模型名（示例），不是默认值；
//   - 没有「默认阈值」（阈值只存在每条规则上）和「每天上限」字段。
// threshold（预填用途）写进同一个 JSON。多出来的键后端 Unmarshal 时忽略、
// 设置值本身原样保存，所以不会报错也不会生效——等后端加字段就能直接用，页面上一句话说明这个状态。
//
// 保留策略（text_retention_days / row_retention_days）是唯一一类「前端不渲染输入框、
// 但必须原样带回」的字段：后端 Config 已声明且按天清理，页面保存时若把它丢了，
// 管理员写在设置里的保留策略就被一次 UI 保存静默抹掉。见 parse/serialize。

/** 设置键：与 internal/model/setting.go 的 SettingKeyRequestAudit 一致。 */
export const REQUEST_AUDIT_SETTING_KEY = 'request_audit';

/** 规则阈值默认值：与 requestaudit.Rule.UnmarshalJSON 的默认 0.8 一致。 */
export const DEFAULT_REQUEST_AUDIT_THRESHOLD = 0.8;

/**
 * 历史上生产用过的决策模型名，仅作示例（文档/演示用）。它**不是**默认兜底：
 * 设置里 model 留空 = 未选齐，relay 直接报错并按「未审查」处理
 * （internal/relay/requestaudit/upstream.go）。
 */
export const REQUEST_AUDIT_FIXED_MODEL = 'gpt-6-luna';

/** 拦截记录原文（sample_text）默认保留天数：与后端 requestaudit.DefaultTextRetentionDays 一致。 */
export const DEFAULT_TEXT_RETENTION_DAYS = 30;

/** 拦截记录整行默认保留天数：与后端 requestaudit.DefaultRowRetentionDays 一致。 */
export const DEFAULT_ROW_RETENTION_DAYS = 180;

export type RequestAuditAction = 'block' | 'warn';

/** 一条审查规则：字段与 internal/relay/requestaudit.Rule 的 JSON tag 逐字对齐。 */
export type RequestAuditRule = {
    id: string;
    name: string;
    enabled: boolean;
    instructions: string;
    action: RequestAuditAction;
    threshold: number;
    /** 本地字面词条（next-1130-3，可缺省）：填了先在本地做字面匹配，不等决策模型。 */
    literals?: string[];
};

/** OpenAI 审查方法块（next-1130-3）：渠道+模型必选无默认，无独立凭据。 */
export type RequestAuditOpenAI = {
    channel_id: number;
    model: string;
    /** 按类别阈值（可缺省）：写了的类别 score >= threshold 命中；没写的走 API 类别标记。 */
    category_thresholds?: Record<string, number>;
};

/** 官方审查类别（与后端 OpenAICategories 一致）。 */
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
    return { enabled: false, channel_id: 0, rules: [], model: '', threshold: 0, scope: 'off', channel_ids: [], openai: null };
}

function finiteOr(value: unknown, fallback: number): number {
    const n = typeof value === 'number' ? value : Number(value);
    return Number.isFinite(n) ? n : fallback;
}

/**
 * 保留天数只接受「正整数」：其它值（0、负数、小数、字符串、null、布尔）都当成缺省。
 * 不做上限 clamp：后端保留原始填写值、只在生效时卡到 MaxRetentionDays，前端多此一举
 * 改写只会让管理员看不出自己填的是多少。
 */
function positiveIntegerOrUndefined(value: unknown): number | undefined {
    return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : undefined;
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
            literals: Array.isArray(rule.literals) ? rule.literals.filter((x): x is string => typeof x === 'string' && x.trim() !== '') : undefined,
        };
    });
    const rawOpenAI = (record.openai && typeof record.openai === 'object' ? record.openai : null) as Record<string, unknown> | null;
    let openai: RequestAuditOpenAI | null = null;
    if (rawOpenAI) {
        const rawThresholds = (rawOpenAI.category_thresholds && typeof rawOpenAI.category_thresholds === 'object' ? rawOpenAI.category_thresholds : {}) as Record<string, unknown>;
        const thresholds: Record<string, number> = {};
        for (const [category, value] of Object.entries(rawThresholds)) {
            const n = finiteOr(value, 0);
            if (n > 0) thresholds[category] = n;
        }
        openai = {
            channel_id: finiteOr(rawOpenAI.channel_id, 0),
            model: typeof rawOpenAI.model === 'string' ? rawOpenAI.model : '',
            category_thresholds: thresholds,
        };
    }
    return {
        config: {
            enabled: record.enabled === true,
            channel_id: finiteOr(record.channel_id, 0),
            rules,
            model: typeof record.model === 'string' ? record.model : '',
            threshold: finiteOr(record.threshold, 0),
            scope: record.scope === 'global' || record.scope === 'channels' ? record.scope : 'off',
            channel_ids: Array.isArray(record.channel_ids) ? record.channel_ids.filter((id): id is number => typeof id === 'number' && id > 0) : [],
            openai,
            // 保留策略只做「原样带回」：正整数才留，0/负/小数/非数字一律当成缺省
            // （不写回，也不编一个值），和后端「0/缺省 = 默认天数」的口径一致。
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
export function serializeRequestAuditConfig(config: RequestAuditConfig): string {
    // 保留策略只在「有正整数」时才写：页面上没有这两个输入框，原样带回即可；
    // 不写 undefined/0，否则后端 JSON 会多出显式 0（虽然后端按缺省读，但没必要）。
    const textRetentionDays = positiveIntegerOrUndefined(config.text_retention_days);
    const rowRetentionDays = positiveIntegerOrUndefined(config.row_retention_days);
    return JSON.stringify({
        enabled: config.enabled,
        channel_id: config.channel_id,
        model: config.model,
        ...(textRetentionDays !== undefined ? { text_retention_days: textRetentionDays } : {}),
        ...(rowRetentionDays !== undefined ? { row_retention_days: rowRetentionDays } : {}),
        threshold: config.threshold,
        scope: config.scope,
        channel_ids: config.channel_ids,
        ...(config.openai ? {
            openai: {
                channel_id: config.openai.channel_id,
                model: config.openai.model,
                ...(config.openai.category_thresholds && Object.keys(config.openai.category_thresholds).length > 0
                    ? { category_thresholds: config.openai.category_thresholds }
                    : {}),
            },
        } : {}),
        rules: config.rules.map((rule) => ({
            id: rule.id.trim(),
            name: rule.name.trim(),
            enabled: rule.enabled,
            instructions: rule.instructions,
            action: rule.action,
            threshold: rule.threshold,
            ...(rule.literals && rule.literals.length > 0 ? { literals: rule.literals } : {}),
        })),
    });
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

/**
 * 一条规则是否带「能用的本地字面词条」：启用 + 至少一条去掉首尾空白后非空。
 *
 * 只空白（`['   ']`）不算：后端 ParseConfig 会逐条 TrimSpace 并丢掉空串，全空就变成
 * 「没有字面词条」——前端若把 `length > 0` 当成可用，就会出现「保存成功但一种审查方法
 * 都没跑」的假启用。
 */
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
        decisions: config.channel_id > 0 && config.model.trim() !== '',
        openai: Boolean(config.openai && config.openai.channel_id > 0 && (config.openai.model ?? '').trim() !== ''),
        local: config.rules.some(ruleHasUsableLiterals),
    };
}

/**
 * 前端保存前拦截码（与 lane B 的保存契约同一套语义）：
 *   - decisionsIncomplete：决策模型只填了渠道/只填了模型（半填）；
 *   - openaiIncomplete：OpenAI 块开了但渠道或模型缺一；
 *   - noMethod：总开关要启用，却一种完整的审查方法都没有。
 * 返回 null = 可以交给后端保存校验。
 */
export type RequestAuditSaveIssue = 'decisionsIncomplete' | 'openaiIncomplete' | 'noMethod' | null;

export function requestAuditSaveIssue(config: RequestAuditConfig): RequestAuditSaveIssue {
    // 总开关关着的时候什么配置都能存（先配后开是正常顺序）。
    if (!config.enabled) return null;
    const hasChannel = config.channel_id > 0;
    const hasModel = config.model.trim() !== '';
    // 半填是坏配置：只有渠道或只有模型都不算「决策方法可用」，也不允许静默保存。
    if (hasChannel !== hasModel) return 'decisionsIncomplete';
    if (config.openai && (config.openai.channel_id <= 0 || (config.openai.model ?? '').trim() === '')) return 'openaiIncomplete';
    const methods = requestAuditMethods(config);
    return methods.decisions || methods.openai || methods.local ? null : 'noMethod';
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

// 这里不再提供「按 Key 改审查开关 / 阈值」的整行体拼装（原 APIKeyAuditPatch / apiKeyAuditBody）：
// 这两个字段已在 next-1129b 退役（后端 model.APIKey 不再声明，审查范围改成全局设置三档），
// 仓库内也没有调用方。留着只会让人再写成一份「回传 request_audit」的 body。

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
    /** 审查方法：local / openai / decisions；旧行为空 = decisions。 */
    method?: string;
    /** OpenAI 命中类别（逗号串）。 */
    categories?: string;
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

// ── 审查费用聚合：GET /api/v1/request-audit/cost?days=N（next-1130-3 接线）──
// cost 恒 0：OpenAI 精确零费用，decisions 费用估算未实现（占位，不拿空数据冒充零）。

export type RequestAuditCostDay = {
    date: string;
    openai_calls: number;
    decisions_calls: number;
    local_runs: number;
    // 配置不完整·未审（legacy 合成）：单列——它不是调用，混进调用数会误导（用户 11-29 裁定）。
    config_incomplete: number;
    blocked: number;
    warned: number;
    calls: number;
    input_tokens: number;
    output_tokens: number;
    cost: number;
};

export function useRequestAuditCost(days = 7) {
    return useQuery({
        queryKey: ['request-audit', 'cost', days],
        queryFn: () => apiClient.get<{ rows: RequestAuditCostDay[] }>(`/api/v1/request-audit/cost?days=${days}`),
    });
}
