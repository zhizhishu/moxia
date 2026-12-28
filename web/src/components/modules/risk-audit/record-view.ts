// 记录行只读后端当时保存的命中和费用，不用当前规则或价目表重算。
import { formatAuditCost } from './cost-series';
import { normalizePresetLocale } from './rule-presets';
import type { RequestAuditRecord } from '@/api/endpoints/request-audit';

export type AuditMethodKey = 'local' | 'reply_local' | 'openai' | 'decisions' | 'unknown';

export type AuditCallState = 'upstream' | 'cache' | 'notCalled';

type MethodFields = Pick<RequestAuditRecord, 'method' | 'policy_event'>;
type CallFields = MethodFields & Pick<RequestAuditRecord, 'called' | 'verdict' | 'reason' | 'cache_hit' | 'dispatch_count' | 'usage_state'>;

/**
 * 这条记录的 reason 是否在说「配置不完整」。后端会把多方法的原因用「; 」拼起来
 * （如 `decisions: config_incomplete`、`openai: timeout; decisions: config_incomplete`），
 * 所以按段比对，不能只认整个字符串完全相等。
 */
export function recordConfigIncomplete(record: Pick<RequestAuditRecord, 'reason'>): boolean {
    return (record.reason ?? '').split(';').some((part) => part.trim().split(': ').pop() === 'config_incomplete');
}

/** 这条记录属于哪种审查方法。policy 事件返回 null（事件行不套方法）；未知非空 method 返回 unknown。 */
export function recordMethod(record: MethodFields): AuditMethodKey | null {
    if (record.policy_event) return null;
    const raw = (record.method ?? '').trim();
    if (raw === '') return 'decisions';
    if (raw === 'local' || raw === 'reply_local' || raw === 'openai' || raw === 'decisions') return raw;
    return 'unknown';
}

/** 是否真调了上游 / 命中指纹缓存 / 完全没调用。 */
export function recordCallState(record: CallFields): AuditCallState {
    const method = recordMethod(record);
    if (method === 'reply_local' || !method) return 'notCalled';
    if (record.called === true) return 'upstream';
    if (record.cache_hit === true) return 'cache';
    if (record.dispatch_count != null) return 'notCalled';
    if (method === 'openai' && record.called === false && record.verdict === 'pass' && !record.reason?.trim()) return 'cache';
    if (method !== 'decisions') return 'notCalled';
    if (record.verdict === 'unaudited' || recordConfigIncomplete(record)) return 'notCalled';
    const clean = (record.reason ?? '').trim() === '';
    return clean && (record.verdict === 'pass' || record.verdict === 'block') ? 'cache' : 'notCalled';
}

/** OpenAI 优先显示类别，旧行从 openai:* 取；不把别的引擎规则当成 OpenAI 类别。 */
export function recordHitInfo(record: MethodFields & Pick<RequestAuditRecord, 'categories' | 'rules_hit'>): string | null {
    const method = recordMethod(record);
    if (!method) return null;
    const split = (raw?: string) => (raw ?? '').split(',').map((part) => part.trim()).filter(Boolean);
    let hits = split(record.rules_hit);
    if (method === 'openai') {
        const categories = split(record.categories);
        hits = (categories.length ? categories : hits.filter((hit) => hit.startsWith('openai:')))
            .map((hit) => hit.replace(/^openai:/, '').trim()).filter(Boolean);
    }
    return [...new Set(hits)].join(' · ') || null;
}

const COST_COPY = {
    zh_hans: { free: '免费', missing: '未提供费用', partial: '部分', cache: '缓存 · $0', unpriced: '缺单价' },
    zh_hant: { free: '免費', missing: '未提供費用', partial: '部分', cache: '快取 · $0', unpriced: '缺單價' },
    en: { free: 'Free', missing: 'Cost unknown', partial: 'Partial', cache: 'Cached · $0', unpriced: 'No price' },
};

/** 政策事件不是审查调用；缺价、无费用字段和实际零元分开处理。 */
export function recordCostLabel(record: CallFields & { cost?: number; cost_state?: string }, locale: string): string {
    const method = recordMethod(record);
    if (!method || method === 'unknown') return '';
    const copy = COST_COPY[normalizePresetLocale(locale)];
    if (method === 'local' || method === 'reply_local') return copy.free;
    if (recordCallState(record) === 'cache') return copy.cache;
    if (!record.called) return '—';
    if (record.cost_state === 'platform_unpriced') return copy.unpriced;
    if (record.usage_state === 'partial' && record.cost != null && record.cost > 0) {
        return copy.partial + ' ' + formatAuditCost(record.cost, 0, copy.unpriced);
    }
    if (record.cost_state === 'platform_unknown' || record.usage_state === 'missing' ||
        (!record.usage_state && !record.cost)) return copy.missing;
    if (record.cost == null) return '—';
    const amount = formatAuditCost(record.cost, 0, copy.unpriced);
    return record.cost_state === 'platform_estimated' ? '≈' + amount : amount;
}

/** 徽标种类：顺序即优先级（拦截 > 部分未覆盖 > 放行但命中 > 放行 > 已解除 > 配置不完整 > 未审）。 */
export type RecordVerdictKind =
    | 'block'
    | 'partiallyUncovered'
    | 'observe'
    | 'warn'
    | 'pass'
    | 'released'
    | 'configIncomplete'
    | 'unaudited';

/** 徽标色调：warn 是 ui-bits 里的琥珀色（放行但有规则命中）。 */
export type RecordVerdictTone = 'bad' | 'ok' | 'warn' | 'off';

type VerdictFields = Pick<RequestAuditRecord, 'reason' | 'rules_hit'> & { verdict: RequestAuditRecord['verdict'] | 'warn' };

/**
 * 放行但只审了一部分：verdict 仍是 pass，reason 用 `partially uncovered:` 说明覆盖不全。
 * 旧口径的 `uncovered categories:` 是同一件事（OpenAI 类别没回分数），一并认。
 */
export function recordPartiallyUncovered(record: Pick<VerdictFields, 'verdict' | 'reason'>): boolean {
    if (record.verdict !== 'pass') return false;
    const reason = record.reason ?? '';
    return reason.startsWith('partially uncovered:') || reason.startsWith('uncovered categories:');
}

/** rules_hit 是逗号串：空串、纯空白、纯逗号都不算命中。 */
function recordHasRulesHit(record: Pick<RequestAuditRecord, 'rules_hit'>): boolean {
    return (record.rules_hit ?? '').split(',').some((rule) => rule.trim() !== '');
}

/**
 * 这条记录的徽标种类。warn = 放行 + 命中了规则（rules_hit 非空白）：既不是拦截也不是干净通过，
 * 页面要用琥珀色说清楚「放行了但命中了」。其余优先级与旧口径逐条保持一致。
 */
export function recordVerdictKind(record: VerdictFields): RecordVerdictKind {
    if (record.verdict === 'block') return 'block';
    if (record.verdict === 'observe') return 'observe';
    if (record.verdict === 'warn') return 'warn';
    if (recordPartiallyUncovered(record)) return 'partiallyUncovered';
    if (record.verdict === 'pass') return recordHasRulesHit(record) ? 'warn' : 'pass';
    if (record.verdict === 'released') return 'released';
    if (recordConfigIncomplete(record)) return 'configIncomplete';
    return 'unaudited';
}

/** 种类 → 色调：拦截红、放行（含已解除）绿、放行但命中琥珀，其余中性灰。 */
export function recordVerdictToneOf(kind: RecordVerdictKind): RecordVerdictTone {
    if (kind === 'block') return 'bad';
    if (kind === 'pass' || kind === 'released') return 'ok';
    if (kind === 'warn' || kind === 'observe') return 'warn';
    return 'off';
}

/** 种类 → 文案键（相对 riskAudit 命名空间）：本文件不依赖 next-intl，由调用方自己 t()。 */
export const RECORD_VERDICT_LABEL_KEY: Record<RecordVerdictKind, string> = {
    block: 'records.verdictBlock',
    partiallyUncovered: 'records.verdictPartiallyUncovered',
    observe: 'records.verdictObserve',
    warn: 'records.verdictWarn',
    pass: 'records.verdictPass',
    released: 'records.verdictReleased',
    configIncomplete: 'records.verdictConfigIncomplete',
    unaudited: 'records.verdictUnaudited',
};
