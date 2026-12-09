// 拦截记录里「方法 / 是否调了上游 / 缓存命中」的判定（纯函数，npm test 直接测）。
//
// 只认生产字段（method / called / verdict / reason / policy_event）与已确认口径：
//   - `called === true` 才是「已调上游」；
//   - policy 事件（初次拒绝 / 重发拦截 / 管理员解除）是事件行，不算审查引擎调用，也没有方法可显示；
//   - **只有 method 缺省**（旧行）才按 decisions 读；其它未知非空 method 一律 unknown，页面显示原值，
//     绝不默认成 decisions——那会把不认识的方法误报成「缓存命中」；
//   - 本地方法从不打上游、openai 未调用也不可能是缓存，这两类一律「未调用」；
//   - decisions（含旧行）只在「!called + verdict pass/block + reason 为空」时判指纹命中，其余「未调用」。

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
