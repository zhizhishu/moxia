import type { CreativeItem, CreativeReasoningEffort } from '@/api/endpoints/model-audit';
/* ------------------------------------------------------------------ 鹈鹕测试 */

export const PELICAN_PROMPT = 'Generate an SVG of a pelican riding a bicycle';

/**
 * 鹈鹕图放进隔离框的 srcdoc。
 *
 * 安全靠两层：iframe 只给 `sandbox="allow-scripts"`（**不给** allow-same-origin，
 * 框里的脚本拿不到本站的 cookie、存储和接口），再加一条只允许内联资源的 CSP，
 * 框里的东西连不了外网、也提交不了表单。SVG 包一层最小页面居中铺满。
 */
export const CREATIVE_FRAME_CSP =
    "default-src 'none'; img-src data: blob:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; font-src data:; media-src data: blob:";

export function creativeSrcDoc(item: Pick<CreativeItem, 'format' | 'content'>): string {
    const csp = `<meta http-equiv="Content-Security-Policy" content="${CREATIVE_FRAME_CSP}">`;
    if (item.format === 'html') {
        const content = item.content ?? '';
        // 已经有 <head> 的整页：把 CSP 塞到 head 最前面；没有就包一层。
        if (/<head[\s>]/i.test(content)) return content.replace(/<head([^>]*)>/i, `<head$1>${csp}`);
        return `<!doctype html><html><head>${csp}<meta charset="utf-8"></head><body>${content}</body></html>`;
    }
        const content = item.content ?? '';
    // 有 viewBox 才让它铺满：preserveAspectRatio 默认等比居中，不会变形。
    // 没有 viewBox 的 SVG 强设 100% 宽高只会被拉伸，只给上限、按原尺寸居中。
    const svgSize = /<svg[^>]*\bviewBox\s*=/i.test(content)
        ? 'svg{max-width:100%;max-height:100%;width:100%;height:100%}'
        : 'svg{max-width:100%;max-height:100%}';
    return (
        `<!doctype html><html><head>${csp}<meta charset="utf-8">` +
        '<style>html,body{margin:0;height:100%;background:#fff}body{display:flex;align-items:center;justify-content:center}' +
        svgSize + '</style></head>' +
        `<body>${content}</body></html>`
    );
}

/**
 * 鹈鹕 PNG 栅格化的隔离框 srcdoc（fix-ui1127b-r2 B1）。
 *
 * 威胁边界和显示框一模一样：模型输出的 SVG 是不可信内容，栅格化也必须在
 * 同一个 sandbox="allow-scripts" + 内联 CSP 的隔离框里做——框里 CSP 只放行
 * data:/blob:，SVG 里的外部 <image href>/外部字体根本发不出请求。主页面
 * 从头到尾不碰这段 SVG（早期的实现是主页面 new Image 栅格化，外部引用会
 * 在主页面上下文真实拉取，已废弃）。
 *
 * 框里脚本把 PNG 字节经 postMessage 回传；token 是每次栅格化的一次性随机串，
 * 主页面只认 token 对得上的消息（模型输出在框里，理论上能伪造消息类型，
 * 但猜不到 128 位随机 token）。
 */
export const CREATIVE_PNG_MESSAGE_TYPE = 'moxia-creative-png';

export function creativeRasterSrcDoc(svgContent: string, token: string, width: number, height: number): string {
    const csp = `<meta http-equiv="Content-Security-Policy" content="${CREATIVE_FRAME_CSP}">`;
    const dataUri = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svgContent)}`;
    // 宽高/token 都是主页面算好的数值与随机串，直接嵌进脚本；SVG 本体走 data URI，
    // 不拼进 HTML/JS 源码，不存在注入逃逸面。
    const script =
        '<script>(function(){var img=new Image();' +
        'img.onload=function(){try{' +
        'var c=document.createElement("canvas");c.width=' +
        '${W}' +
        ';c.height=' +
        '${H}' +
        ';var x=c.getContext("2d");if(!x)throw 0;' +
        'x.fillStyle="#ffffff";x.fillRect(0,0,c.width,c.height);x.drawImage(img,0,0,c.width,c.height);' +
        'c.toBlob(function(b){if(!b){done(null);return};b.arrayBuffer().then(function(buf){done(buf)},function(){done(null)})},"image/png")' +
        '}catch(e){done(null)}};' +
        'img.onerror=function(){done(null)};' +
        'function done(png){parent.postMessage({type:"${T}",token:"${K}",png:png},"*",png?[png]:[])};' +
        'img.src="${U}";})();</script>';
    const body = script
        .replace('${W}', String(Math.max(1, Math.round(width))))
        .replace('${H}', String(Math.max(1, Math.round(height))))
        .replace('"${T}"', JSON.stringify(CREATIVE_PNG_MESSAGE_TYPE))
        .replace('"${K}"', JSON.stringify(token))
        .replace('${U}', dataUri);
    return `<!doctype html><html><head>${csp}<meta charset="utf-8"></head><body>${body}</body></html>`;
}

/**
 * 校验并取出栅格化回传消息。返回 undefined = 不是我们的消息（别的 postMessage 流量，
 * 主页面该无视）；null = 是我们的但栅格化失败；ArrayBuffer = PNG 字节。
 * 校验：类型/令牌精确相等、png 只能是 ArrayBuffer 或 null——格式之外的一概不认。
 */
export function creativePNGMessageParse(data: unknown, token: string): ArrayBuffer | null | undefined {
    if (!data || typeof data !== 'object') return undefined;
    const msg = data as { type?: unknown; token?: unknown; png?: unknown };
    if (msg.type !== CREATIVE_PNG_MESSAGE_TYPE) return undefined;
    if (typeof token !== 'string' || token.length < 16 || msg.token !== token) return undefined;
    if (msg.png === null) return null;
    if (msg.png instanceof ArrayBuffer && msg.png.byteLength > 0) return msg.png;
    return undefined;
}

/** 每次栅格化的一次性令牌：128 位随机，框里的不可信脚本猜不到。 */
export function creativePNGToken(): string {
    const buf = new Uint8Array(16);
    crypto.getRandomValues(buf);
    return Array.from(buf, (b) => b.toString(16).padStart(2, '0')).join('');
}

export const CREATIVE_EFFORT_OPTIONS: readonly { value: CreativeReasoningEffort; label: string }[] = [
    { value: 'off', label: '关闭' }, { value: 'low', label: '低' }, { value: 'medium', label: '中' },
    { value: 'high', label: '高（默认）' }, { value: 'xhigh', label: '极高' }, { value: 'max', label: '最高' },
];

export function creativeEffortLabel(effort?: string): string {
    const labels: Record<string, string> = { off: '关思考', low: '低思考', medium: '中思考', high: '高思考', xhigh: '极高思考', max: '最高思考', enabled: '开启（不分档）', minimal: '最低思考', unsupported: '不支持' };
    return effort && Object.hasOwn(labels, effort) ? labels[effort] : '';
}

export function creativeEffortMetaText(effort?: string, effective?: string): string {
    const requested = creativeEffortLabel(effort);
    if (!requested || !effective || effective === effort) return requested;
    if (effective === 'unsupported') return `${requested}（模型不支持）`;
    const budget = /^budget:(\d{1,8})$/.exec(effective);
    if (budget) return `${requested}（预算 ${Number(budget[1]).toLocaleString('en-US')} token）`;
    const label = creativeEffortLabel(effective);
    return label ? `${requested}→${label}` : requested;
}
export function creativeMeta(item: Pick<CreativeItem, 'duration_ms' | 'output_tokens' | 'input_tokens' | 'reasoning_effort' | 'effective_reasoning_effort' | 'reasoning_tokens'>): string {
    const parts: string[] = [];
    if (item.duration_ms > 0) parts.push(`${Math.max(1, Math.round(item.duration_ms / 1000))} 秒`);
    const tokens = (item.output_tokens ?? 0) + (item.input_tokens ?? 0);
    if (tokens > 0) parts.push(`${tokens.toLocaleString('en-US')} token`);
    const effort = creativeEffortMetaText(item.reasoning_effort, item.effective_reasoning_effort);
    if (effort) parts.push(effort);
    if (typeof item.reasoning_tokens === 'number') parts.push(`思考 ${item.reasoning_tokens.toLocaleString('en-US')}`);
    return parts.join(' · ');
}

/**
 * 排队中卡片上的那句话，只用后端给的全局队列位置（不自己编号）：
 *
 * - position > 1：前面还有 position-1 张（队列是全库一条，跨轮次跨用户）；
 * - position === 1：下一个就轮到它；
 * - 没有这个字段（老后端 / 刚刚入队还没读出来 / 并发被删）：退回原来那句「排队中…」。
 */
export function creativeQueueText(item: Pick<CreativeItem, 'status' | 'queue_position'>): string {
    if (item.status !== 'pending') return '';
    const raw = item.queue_position;
    // 只认正整数：0/负数/小数/NaN 一律当「没读到」，宁可不说位置也不能说错。
    const position = typeof raw === 'number' && Number.isInteger(raw) && raw > 0 ? raw : 0;
    if (position > 1) return `排队中（前面还有 ${position - 1} 张）`;
    if (position === 1) return '即将开始…';
    return '排队中…';
}

/** 没出成图时卡片上那句话。失败原因优先用后端给的 item.error（真因），没给才回落通用文案。 */
export function creativeFailureText(item: Pick<CreativeItem, 'status' | 'error' | 'kind' | 'queue_position'>): string {
    switch (item.status) {
        case 'pending':
            return creativeQueueText(item);
        case 'running':
            return '正在出图…';
        case 'timeout':
            return item.error || '超时了';
        case 'invalid':
            // 后端会说清楚为什么（回复是空的 / 没返回合法的 SVG/HTML / 图太大…），照实显示。
            return item.error || (item.kind === 'html' ? '没返回能用的 HTML' : '没返回合法 SVG');
        case 'failed':
            return item.error ? `没出成：${item.error}` : '没出成';
        default:
            return '';
    }
}

/* ---------------------------- SVG 自动存 PNG ---------------------------- */

/** 这张图有没有自动存的 PNG（列表只带 png_size，字节另取）。 */
export function creativeHasPNG(item: Pick<CreativeItem, 'png_size'>): boolean {
    return (item.png_size ?? 0) > 0;
}

/** 要不要给这张图自动截 PNG：出完、是 SVG、有内容、还没有 PNG。 */
export function creativePNGCandidate(item: Pick<CreativeItem, 'status' | 'format' | 'content' | 'png_size'>): boolean {
    return item.status === 'done' && item.format === 'svg' && item.content !== '' && !creativeHasPNG(item);
}

/** 下载时用的文件名，与后端 Content-Disposition 里的名字一致。 */
export function creativePNGFileName(item: Pick<CreativeItem, 'id'>): string {
    return `creative-${item.id}.png`;
}

/**
 * 从 SVG 里读出「这张图本来的尺寸」：优先 <svg> 的 width/height 属性（px 数字），
 * 退回 viewBox 的宽高。都读不出返回 null（栅格化时退回默认尺寸）。
 * 百分比 / em / 负数 / 0 一律不算数。
 */
export function creativeSVGIntrinsicSize(content: string): { width: number; height: number } | null {
    const open = /<svg\b[^>]*>/i.exec(content);
    if (!open) return null;
    const attrs = open[0];
    const px = (name: string): number | null => {
        const m = new RegExp(`(?:^|\\s)${name}\\s*=\\s*["']([^"']*)["']`, 'i').exec(attrs);
        const raw = (m?.[1] ?? '').trim().replace(/px$/i, '');
        if (!/^\d+(\.\d+)?$/.test(raw)) return null;
        const n = Number(raw);
        return n > 0 ? n : null;
    };
    const w = px('width');
    const h = px('height');
    if (w !== null && h !== null) return { width: w, height: h };
    const vb = /(?:^|\s)viewBox\s*=\s*["']([^"']*)["']/i.exec(attrs);
    if (vb) {
        const parts = vb[1].trim().split(/[\s,]+/).map(Number);
        if (parts.length === 4 && parts.every((n) => Number.isFinite(n)) && parts[2] > 0 && parts[3] > 0) {
            return { width: parts[2], height: parts[3] };
        }
    }
    // 只有一边时按 1:1 补另一边（浏览器对缺尺寸的 SVG 也这么猜）。
    if (w !== null) return { width: w, height: w };
    if (h !== null) return { width: h, height: h };
    return null;
}

/**
 * 栅格化目标尺寸：长边夹在 [512, 2048]，短边按比例；读不出尺寸时用 1024×768。
 * 下限避免小图存出缩略图，上限避免超大 SVG 存出几十 MB 的 PNG。
 */
export function creativePNGRasterSize(intrinsic: { width: number; height: number } | null): { width: number; height: number } {
    let width = intrinsic?.width ?? 0;
    let height = intrinsic?.height ?? 0;
    if (!(width > 0) || !(height > 0)) {
        width = 1024;
        height = 768;
    }
    const long = Math.max(width, height);
    const scale = long < 512 ? 512 / long : long > 2048 ? 2048 / long : 1;
    return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) };
}
