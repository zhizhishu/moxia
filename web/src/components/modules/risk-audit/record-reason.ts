// 拦截记录 reason 的白话化（纯函数、零运行时依赖：不 import 任何东西，npm test 直接测）。
//
// 只认后端真写出来的那几种语法（internal/relay/requestaudit/requestaudit.go 与
// internal/relay/request_audit_hook.go）：
//   - 单方法 method.Reason 形如 `<error>`、`uncovered input: <a>, <b>`、
//     `uncovered categories: hate,self-harm`，OpenAI 段后还可能再拼一段 `; uncovered input: …`；
//   - 放行但只审了一部分的行，reason 前缀是 `partially uncovered: `；
//   - 整笔都没审成时 outcome.Reason 是 `local: …; openai: …; decisions: …` 的分段拼接。
// 认不出的段一律原样透出：宁可显示上游原话，也不吞掉原因；这里不脱敏、不改写任何原文。
// 词条键都相对 riskAudit 命名空间（页面那边就是 t('records.xxx')）。

/** 页面翻译函数：本文件只用 t(key) 与 t(key, params) 两种形式。 */
type Translator = (key: string, params?: Record<string, string | number>) => string;

/** 多段原因之间的连接符：分号留给原始 reason，展示层用中点。 */
const JOINT = ' · ';

/** 固定错误串 → 词条键。整串相等才命中（这些串内部没有逗号，前缀已剥掉）。 */
const EXACT_REASON: Record<string, string> = {
    'text exceeds 12000 characters': 'records.reasonTextTooLong',
    'content part is not supported': 'records.reasonUnsupportedPart',
    'audio is not supported': 'records.reasonAudio',
    'video is not supported': 'records.reasonVideo',
    'file is not supported': 'records.reasonFile',
    'image exceeds 20 MiB': 'records.reasonImageTooLarge',
    'request body exceeds 32 MiB': 'records.reasonBodyTooLarge',
    'remote image URL is not fetched': 'records.reasonRemoteImage',
    'no auditable input (uncovered)': 'records.reasonNoInput',
    config_incomplete: 'records.reasonConfigIncomplete',
};

/**
 * 上游状态：`moderations upstream status 429` / `decisions upstream status 500`，
 * 新后端还会补 ` (<code>: <message>)` 的简短 detail（里面有逗号）。detail 必须整段取走，
 * 否则它会被当成 uncovered 输入清单按逗号切开，一句话碎成两段。
 */
const UPSTREAM_STATUS = /^(moderations|decisions) upstream status (\d+)\s*(?:\(([\s\S]*)\))?$/;

/** 超时是 Go HTTP 客户端错误串（`Post "https://…": context deadline exceeded`），只认这一句。 */
const TIMEOUT_MARKER = 'context deadline exceeded';

/** 方法 / 覆盖度前缀：后端逐段拼上去的，剥干净才是真正的原因。 */
const REASON_PREFIXES = ['partially uncovered: ', 'local: ', 'openai: ', 'decisions: ', 'uncovered input: '];

/** 剥掉所有前缀；`list` = 这段是 uncovered 输入清单（后端按 `, ` 拼接）。 */
function stripReasonPrefixes(segment: string): { text: string; list: boolean } {
    let text = segment.trimStart();
    let list = false;
    for (let stripped = true; stripped;) {
        stripped = false;
        for (const prefix of REASON_PREFIXES) {
            if (!text.startsWith(prefix)) continue;
            if (prefix === 'uncovered input: ') list = true;
            text = text.slice(prefix.length).trimStart();
            stripped = true;
        }
    }
    return { text: text.trimEnd(), list };
}

/** 一段原因（前缀已剥）→ 展示文案：认得就白话，认不得原样返回。 */
function reasonPiece(text: string, t: Translator): string {
    if (Object.hasOwn(EXACT_REASON, text)) return t(EXACT_REASON[text]);
    const status = UPSTREAM_STATUS.exec(text);
    if (status) {
        const [, method, code, detail = ''] = status;
        const label = method === 'decisions'
            ? t('records.reasonDecisionsStatus', { code })
            : code === '429'
                ? t('records.reasonUpstream429')
                : code === '400'
                    ? t('records.reasonUpstream400')
                    : t('records.reasonUpstreamStatus', { code });
        const trimmed = detail.trim();
        return trimmed === '' ? label : t('records.reasonWithDetail', { text: label, detail: trimmed });
    }
    if (text.includes(TIMEOUT_MARKER)) return t('records.reasonTimeout');
    return text;
}

/**
 * 记录 reason → 一句白话。空 reason 给空串；多段（后端用 `; ` 拼接）用 ` · ` 连起来，
 * 同一个原因重复出现只留一份。认不出的段落原样保留，绝不丢信息。
 */
export function formatRecordReason(
    reason: string | undefined | null,
    t: (key: string, params?: Record<string, string | number>) => string,
): string {
    const raw = reason ?? '';
    if (raw.trim() === '') return '';
    const pieces: string[] = [];
    const seen = new Set<string>();
    const add = (piece: string) => {
        const value = piece.trim();
        if (value === '' || seen.has(value)) return;
        seen.add(value);
        pieces.push(value);
    };
    for (const segment of raw.split('; ')) {
        const { text, list } = stripReasonPrefixes(segment);
        if (text === '') continue;
        // 只有 uncovered 输入清单按逗号拆：上游 detail 里的逗号属于同一段，不能切。
        if (list) for (const item of text.split(', ')) add(reasonPiece(item.trim(), t));
        else add(reasonPiece(text, t));
    }
    return pieces.join(JOINT);
}
