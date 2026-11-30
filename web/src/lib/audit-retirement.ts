/**
 * 已退役探针的名单与纯谓词：模型检测页与日志详情共用的**唯一口径**。
 *
 * 为什么单独放 lib，而不是留在 components/modules/model-audit/v6.ts：
 *   - 日志详情只需要这张表和两个判断，不该为了它把整个 v6 拖进来；
 *   - 两处各写一份「哪些探针退役了」迟早会漂移，而漂移的表现是旧报告少显示
 *     或多显示一行——都是没有人会收到信号的静默错误。
 *
 * 退役的 ID 已经不在 AuditProbeId 联合里了，所以这里一律按宽松字符串认：
 * 只认名单里的这几个，未知/更早的旧 ID 一律保留（不许误删）。
 */

/** 前端已退役的探针：入口、勾选、结果行、日志详情都不再展示它们。 */
export const RETIRED_PROBE_IDS: readonly string[] = [
    'identity',
    'system_prompt',
    'glitch',
    'signature',
    'context_canary',
    'echo_rewrite',
    'tokenizer_id',
    'tokenizer_baseline',
];

/** 旧报告要点行里退役的 kind（注意是 tokenizer，不是 tokenizer_id）。 */
export const RETIRED_HIGHLIGHT_KINDS: readonly string[] = ['tokenizer', 'system_prompt', 'signature'];

const RETIRED_PROBE_SET = new Set<string>(RETIRED_PROBE_IDS);
const RETIRED_HIGHLIGHT_SET = new Set<string>(RETIRED_HIGHLIGHT_KINDS);

/** 这一项是不是退役探针。只认那八个，未知/旧 ID 返回 false。 */
export function isRetiredProbeId(value: unknown): boolean {
    return typeof value === 'string' && RETIRED_PROBE_SET.has(value.trim().toLowerCase());
}

/** 这条要点行是不是退役 kind。未知 kind 返回 false（保留）。 */
export function isRetiredHighlightKind(value: unknown): boolean {
    return typeof value === 'string' && RETIRED_HIGHLIGHT_SET.has(value.trim().toLowerCase());
}
