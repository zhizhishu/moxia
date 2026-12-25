/**
 * 日志正文（请求内容 / 响应内容 / 真实出站请求体）里的图片占位符。
 *
 * 后端（internal/relay/log_image_capture.go）把内联图片另存成文件，正文里只留：
 *   [image: image/png, 245KB, id=<64 位 sha256>]             ← 已保存，可看原图
 *   [image omitted: image/png, 12MB, too large]              ← 没存，后面是原因
 *   [image omitted: image/png, 12MB, save queue full or disk pressure]
 *                                                            ← 存盘队列忙 / 磁盘压力
 *   [image omitted: image/png, 12MB]                         ← 旧格式 / 不是可识别的图片
 * 这里只做纯解析，不碰 React，方便单测。
 */

export type LogImageOmitReason =
    | 'too large'
    | 'too many images'
    | 'request image limit reached'
    | 'save queue full';

export type SavedImagePlaceholder = {
    kind: 'saved';
    mime: string;
    size: string;
    hash: string;
    raw: string;
};

export type OmittedMediaPlaceholder = {
    kind: 'omitted';
    media: 'image' | 'audio' | 'video' | 'file';
    mime: string;
    size: string;
    reason: LogImageOmitReason | null;
    raw: string;
};

export type LogMediaPlaceholder = SavedImagePlaceholder | OmittedMediaPlaceholder;

const MIME = '[A-Za-z0-9.+/-]{1,64}';
const SIZE = '\\d+(?:B|KB|MB|GB)';
const HASH = '[0-9a-f]{64}';

const SAVED_IMAGE_PATTERN = `\\[image: (${MIME}), (${SIZE}), id=(${HASH})\\]`;
const SAVED_RE = new RegExp(`^${SAVED_IMAGE_PATTERN}$`);
// 只做「有没有」探测：非全局正则没有 lastIndex 状态，反复调用、与切分交替调用都不会串。
const SAVED_PROBE_RE = new RegExp(SAVED_IMAGE_PATTERN);
// 后端把「队列忙」和「磁盘压力」合成一个原因；前端的稳定词表只保留 save queue full。
const OMIT_REASON_PATTERN = 'too large|too many images|request image limit reached|save queue full(?: or disk pressure)?';
const OMITTED_RE = new RegExp(
    `^\\[(image|audio|video|file) omitted: (${MIME}), (${SIZE})(?:, (${OMIT_REASON_PATTERN}))?\\]$`,
);
const HASH_RE = new RegExp(`^${HASH}$`);

export function isLogImageHash(value: unknown): value is string {
    return typeof value === 'string' && HASH_RE.test(value);
}

function normalizeOmitReason(raw: string | undefined): LogImageOmitReason | null {
    if (raw === 'save queue full or disk pressure') return 'save queue full';
    return (raw as LogImageOmitReason | undefined) ?? null;
}

/** 整个字符串恰好是一个占位符时才认；正文里顺带提到的同样文字不算（那是 JSON 树的一个值）。 */
export function parseLogMediaPlaceholder(value: unknown): LogMediaPlaceholder | null {
    if (typeof value !== 'string' || value.length > 200 || value[0] !== '[') return null;
    const saved = SAVED_RE.exec(value);
    if (saved) {
        return { kind: 'saved', mime: saved[1], size: saved[2], hash: saved[3], raw: value };
    }
    const omitted = OMITTED_RE.exec(value);
    if (omitted) {
        return {
            kind: 'omitted',
            media: omitted[1] as OmittedMediaPlaceholder['media'],
            mime: omitted[2],
            size: omitted[3],
            reason: normalizeOmitReason(omitted[4]),
            raw: value,
        };
    }
    return null;
}

export type LogTextSegment =
    | { type: 'text'; text: string }
    | { type: 'image'; placeholder: SavedImagePlaceholder };

/**
 * 纯文本视图（截断后不是合法 JSON 时）里把已保存图片的占位符切出来，其余文字原样。
 * 被截断在占位符中间的那一张认不出来，就当普通文字显示。
 */
export function splitSavedImagePlaceholders(text: string): LogTextSegment[] {
    if (!text || !text.includes('[image: ')) return text ? [{ type: 'text', text }] : [];
    const out: LogTextSegment[] = [];
    let last = 0;
    // 每次现建 matcher：不共享任何可变的 lastIndex，先 contains 再 split 也从头开始。
    for (const m of text.matchAll(new RegExp(SAVED_IMAGE_PATTERN, 'g'))) {
        const start = m.index ?? 0;
        if (start > last) out.push({ type: 'text', text: text.slice(last, start) });
        out.push({ type: 'image', placeholder: { kind: 'saved', mime: m[1], size: m[2], hash: m[3], raw: m[0] } });
        last = start + m[0].length;
    }
    if (last < text.length) out.push({ type: 'text', text: text.slice(last) });
    return out;
}

export function containsSavedImagePlaceholder(text: string | undefined | null): boolean {
    if (!text || !text.includes('[image: ')) return false;
    return SAVED_PROBE_RE.test(text);
}

/** 原因 → 文案 key（log.card.logImage.*）。 */
export function omitReasonKey(reason: LogImageOmitReason | null): string {
    switch (reason) {
        case 'too large':
            return 'omitTooLarge';
        case 'too many images':
            return 'omitTooMany';
        case 'request image limit reached':
            return 'omitOverBudget';
        case 'save queue full':
            return 'omitQueueFull';
        default:
            return 'omitNotSaved';
    }
}

const EXT_BY_MIME: Record<string, string> = {
    'image/png': 'png',
    'image/jpeg': 'jpg',
    'image/gif': 'gif',
    'image/webp': 'webp',
};

/** 下载原图时的文件名。 */
export function logImageFileName(p: Pick<SavedImagePlaceholder, 'hash' | 'mime'>): string {
    return `${p.hash}.${EXT_BY_MIME[p.mime] ?? 'img'}`;
}

export function shortLogImageHash(hash: string): string {
    return hash.length > 12 ? `${hash.slice(0, 12)}…` : hash;
}

export type LogAttachmentLike = {
    hash?: string;
    mime?: string;
    size?: number;
};

/** Format a stored attachment byte size with the same units the backend placeholder uses. */
export function formatLogAttachmentSize(bytes: number | undefined): string {
    const n = typeof bytes === 'number' && Number.isFinite(bytes) && bytes > 0 ? bytes : 0;
    if (n < 1024) return `${n}B`;
    if (n < 1024 * 1024) return `${Math.floor(n / 1024)}KB`;
    if (n < 1024 * 1024 * 1024) return `${Math.floor(n / (1024 * 1024))}MB`;
    return `${Math.floor(n / (1024 * 1024 * 1024))}GB`;
}

/** Convert a saved attachment row from the detail API into the same placeholder card shape. */
export function attachmentToSavedPlaceholder(row: LogAttachmentLike): SavedImagePlaceholder | null {
    if (!row || !isLogImageHash(row.hash)) return null;
    const mime = row.mime && row.mime.length > 0 ? row.mime : 'image/unknown';
    const size = formatLogAttachmentSize(row.size);
    return { kind: 'saved', mime, size, hash: row.hash, raw: `[image: ${mime}, ${size}, id=${row.hash}]` };
}

/** Map backend attachment reasons to the existing omitted-reason copy keys. */
export function attachmentReasonKey(reason: string | undefined): string {
    switch (reason) {
        case 'too large':
        case 'too_large':
        case 'exceeds 64KiB attachment budget':
            return 'omitTooLarge';
        case 'too many images':
            return 'omitTooMany';
        case 'request image limit reached':
            return 'omitOverBudget';
        case 'queue_full':
        case 'save queue full':
        case 'save queue full or disk pressure':
        case 'shutdown':
            return 'omitQueueFull';
        default:
            return 'omitNotSaved';
    }
}
