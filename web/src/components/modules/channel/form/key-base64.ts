/** 只剥前缀的 Bearer；单独一个 Bearer 不是密钥（占位符表里另外拦）。 */
export function stripBearer(value: string): string {
    return String(value ?? '').trim().replace(/^bearer\s+/i, '').trim();
}

/** 裸 key 只认这些「明摆着是密钥」的前缀（掩码也按同一张表留前缀）；随便一个长单词绝不当密钥。 */
export const KEY_PREFIXES = ['sk-ant-', 'sk-proj-', 'sk-or-', 'sk-', 'sk_', 'aiza', 'key-', 'cr_', 'gsk_', 'xai-', 'hf_', 'pplx-', 'r8_', 'nvapi-', 'glsk_', 'csk-', 'ghp_'];
export const PLACEHOLDERS = [/\$\{/, /^\$[A-Za-z_]\w*$/, /^<[^>]*>$/, /^bearer$/i, /^\{\{.*\}\}$/, /^(?:changeme|todo|tbd|none|null|undefined)$/i, /^(?:x{3,}|\.{3,}|\*{3,})$/i, /x{3,}$/i, /your[-_ ]?(?:api[-_ ]?)?key/i, /^(?:api[-_]?key|token|key)$/i];

export function isPlaceholder(value: string): boolean {
    const text = value.trim();
    return !text || PLACEHOLDERS.some((pattern) => pattern.test(text));
}

export function keyShapeOk(value: string): boolean {
    return value.length >= 8 && value.length <= 512 && /^[A-Za-z0-9._~\-+/=:]+$/.test(value);
}

/** 裸 token 是否像密钥：先看明确前缀，再用长度与字符集兜一层。 */
export function looksLikeKey(token: string): boolean {
    const value = stripBearer(token);
    if (value.length < 12 || value.length > 512 || !/^[A-Za-z0-9._~\-+/=]+$/.test(value)) return false;
    const lower = value.toLowerCase();
    return KEY_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

export const MAX_KEY_BYTES = 1024 * 1024;
export const MAX_KEY_COUNT = 1000;
export type DecodeIssue = 'invalid' | 'limit' | 'credential' | 'incompleteCredential' | 'untrustedCredential';
export type KeyDecodeResult =
    | { kind: 'auto' | 'confirm'; keys: string[] }
    | { kind: 'ignore' }
    | { kind: 'blocked'; issue: DecodeIssue };

const ignore = { kind: 'ignore' } as const;
const blocked = (issue: DecodeIssue): KeyDecodeResult => ({ kind: 'blocked', issue });
const unsafe = /[\x00-\x09\x0b\x0c\x0e-\x1f\x7f-\x9f\u200b-\u200f\u202a-\u202e\u2066-\u2069\ufeff]/;
export function overKeyBudget(raw: string) {
    return raw.length > MAX_KEY_BYTES || new TextEncoder().encode(raw).length > MAX_KEY_BYTES;
}

// This input is not a Vertex credential editor. Never expose the parsed object to the caller.
export function credentialIssue(raw: string): DecodeIssue | undefined {
    if (/-----BEGIN [A-Z ]*PRIVATE KEY-----/.test(raw) && !raw.startsWith('{')) return 'credential';
    if (!raw.startsWith('{')) return;
    let record;
    try { record = JSON.parse(raw); } catch { return 'invalid'; }
    if (record.type !== 'service_account' && !('private_key' in record) && !('client_email' in record)) return 'invalid';
    if (record.token_uri !== undefined && record.token_uri !== 'https://oauth2.googleapis.com/token') return 'untrustedCredential';
    return ['project_id', 'client_email', 'private_key'].every((k) => typeof record[k] === 'string' && record[k].trim())
        && /-----BEGIN (?:RSA )?PRIVATE KEY-----/.test(record.private_key) ? 'credential' : 'incompleteCredential';
}

function decodeStrict(s: string): string | undefined {
    if (!/^[A-Za-z0-9+/_-]+={0,2}$/.test(s) || (/[+/]/.test(s) && /[-_]/.test(s))) return;
    const standard = s.replace(/-/g, '+').replace(/_/g, '/');
    const body = standard.replace(/=+$/, '');
    if (body.length % 4 === 1) return;
    const padded = body.padEnd(Math.ceil(body.length / 4) * 4, '=');
    if (body !== standard && standard !== padded) return;
    try {
        const bytes = atob(padded);
        if (btoa(bytes) !== padded) return;
        return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(Uint8Array.from(bytes, (c) => c.charCodeAt(0)));
    } catch { return; }
}

export function inspectKey(input: string): KeyDecodeResult {
    if (overKeyBudget(input)) return blocked('limit');
    const raw = stripBearer(input);
    const outerIssue = credentialIssue(raw);
    if (outerIssue) return blocked(outerIssue);
    const marker = /^(?:base64|b64):/i.exec(raw);
    const payload = marker ? raw.slice(marker[0].length) : raw;
    if (!marker && (payload.length < 16 || KEY_PREFIXES.some((prefix) => payload.toLowerCase().startsWith(prefix))
        || /[.\s:$]/.test(payload) || isPlaceholder(payload))) return ignore;
    const rejected = marker ? blocked('invalid') : ignore;
    const text = decodeStrict(payload);
    if (!text || unsafe.test(text) || /\r(?!\n)/.test(text)) return rejected;
    const value = text.trim();
    const issue = credentialIssue(value);
    if (issue) return issue === 'invalid' ? rejected : blocked(issue);
    let items: unknown;
    if (value.startsWith('[')) {
        try { items = JSON.parse(value); } catch { return rejected; }
    } else items = value.split(/\r?\n|,/);
    if (!Array.isArray(items) || !items.length) return rejected;
    if (items.length > MAX_KEY_COUNT) return blocked('limit');
    for (const v of items) {
        if (typeof v === 'object' && v && ('type' in v && v.type === 'service_account' || 'private_key' in v)) return blocked('credential');
    }
    if (!items.every((v) => typeof v === 'string' && !unsafe.test(v) && !/[\r\n]/.test(v))) return rejected;
    const keys = (items as string[]).map(stripBearer);
    for (const key of keys) {
        const secret = credentialIssue(key);
        if (secret) return blocked(secret);
        if (!/^[A-Za-z0-9._~+/=-]{4,512}$/.test(key) || isPlaceholder(key) || /^ya29\.|^(?:[\w-]+\.){2,4}[\w-]+$/i.test(key)) return rejected;
    }
    return { kind: (keys.every((k) => k.length >= 16 && looksLikeKey(k)) || (marker && keys.length === 1)) ? 'auto' : 'confirm', keys };
}
