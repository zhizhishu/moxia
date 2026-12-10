// 拦截记录里「方法 / 是否调了上游 / 缓存命中 / 徽标」的判定（纯函数，npm test 直接测）。
//
// 只认生产字段（method / called / verdict / reason / rules_hit / policy_event）与已确认口径：
//   - `called === true` 才是「已调上游」；
//   - policy 事件（初次拒绝 / 重发拦截 / 管理员解除）是事件行，不算审查引擎调用，也没有方法可显示；
//   - **只有 method 缺省**（旧行）才按 decisions 读；其它未知非空 method 一律 unknown，页面显示原值，
//     绝不默认成 decisions——那会把不认识的方法误报成「缓存命中」；
//   - 本地方法从不打上游、openai 未调用也不可能是缓存，这两类一律「未调用」；
//   - decisions（含旧行）只在「!called + verdict pass/block + reason 为空」时判指纹命中，其余「未调用」；
//   - 徽标先看拦截，再看「部分未覆盖」，然后是「放行但命中了规则」（warn，琥珀色）——
//     命中了却仍放行不是干净通过，不能和普通放行同一个绿标。

import type { RequestAuditRecord } from '@/api/endpoints/request-audit';

export type AuditMethodKey = 'local' | 'openai' | 'decisions' | 'unknown';

export type AuditCallState = 'upstream' | 'cache' | 'notCalled';

type MethodFields = Pick<RequestAuditRecord, 'method' | 'policy_event'>;
type CallFields = MethodFields & Pick<RequestAuditRecord, 'called' | 'verdict' | 'reason'>;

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
    if (raw === 'local' || raw === 'openai' || raw === 'decisions') return raw;
    return 'unknown';
}

/** 是否真调了上游 / 命中指纹缓存 / 完全没调用。 */
export function recordCallState(record: CallFields): AuditCallState {
    if (record.called === true) return 'upstream';
    // policy 事件 / 本地 / OpenAI 未调用 / 未知方法：都不该写成「缓存命中」。
    if (recordMethod(record) !== 'decisions') return 'notCalled';
    if (record.verdict === 'unaudited' || recordConfigIncomplete(record)) return 'notCalled';
    const clean = (record.reason ?? '').trim() === '';
    return clean && (record.verdict === 'pass' || record.verdict === 'block') ? 'cache' : 'notCalled';
}

/** 徽标种类：顺序即优先级（拦截 > 部分未覆盖 > 放行但命中 > 放行 > 已解除 > 配置不完整 > 未审）。 */
export type RecordVerdictKind =
    | 'block'
    | 'partiallyUncovered'
    | 'warn'
    | 'pass'
    | 'released'
    | 'configIncomplete'
    | 'unaudited';

/** 徽标色调：warn 是 ui-bits 里的琥珀色（放行但有规则命中）。 */
export type RecordVerdictTone = 'bad' | 'ok' | 'warn' | 'off';

type VerdictFields = Pick<RequestAuditRecord, 'verdict' | 'reason' | 'rules_hit'>;

/**
 * 放行但只审了一部分：verdict 仍是 pass，reason 用 `partially uncovered:` 说明覆盖不全。
 * 旧口径的 `uncovered categories:` 是同一件事（OpenAI 类别没回分数），一并认。
 */
export function recordPartiallyUncovered(record: Pick<RequestAuditRecord, 'verdict' | 'reason'>): boolean {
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
    if (kind === 'warn') return 'warn';
    return 'off';
}

/** 种类 → 文案键（相对 riskAudit 命名空间）：本文件不依赖 next-intl，由调用方自己 t()。 */
export const RECORD_VERDICT_LABEL_KEY: Record<RecordVerdictKind, string> = {
    block: 'records.verdictBlock',
    partiallyUncovered: 'records.verdictPartiallyUncovered',
    warn: 'records.verdictWarn',
    pass: 'records.verdictPass',
    released: 'records.verdictReleased',
    configIncomplete: 'records.verdictConfigIncomplete',
    unaudited: 'records.verdictUnaudited',
};
