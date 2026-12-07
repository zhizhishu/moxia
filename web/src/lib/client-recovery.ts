import { BUILD_ID } from '@/lib/info';

// 路由 chunk 恢复的唯一实现：认「资源没加载到」这类错误、按 tab 预算自动刷新一次、给出可安全复制的诊断。
// 零外部依赖（只读 @/lib/info 的 BUILD_ID，路由 id 用本地白名单）：最坏情况下也得能跑。
/** sessionStorage 预算键：一个 tag 一条记录。 */
export const CHUNK_RECOVERY_KEY = 'moxia:chunk-recovery:v1';
/** 同一个 tab 两次自动刷新的最小间隔（10 分钟）；换构建也不重置。 */
export const CHUNK_RECOVERY_WINDOW_MS = 10 * 60 * 1000;
/** 启动守卫握手事件：app.tsx 挂载成功后 dispatch，layout.tsx 内联脚本据此拆定时器/监听。 */
export const BOOT_EVENT_NAME = 'moxia:booted';
export type ChunkRecoveryRecord = { ts: number; count: number; buildId: string; reason: string };
/** 诊断输入：error 必填；routeId 会按已知路由白名单收窄。 */
export interface ChunkDiagnosticsInput {
    error: unknown;
    routeId?: string;
}
export type ChunkFailureReason = 'chunk-load-error' | 'loading-chunk-failed' | 'loading-css-chunk-failed'
    | 'dynamic-import-failed' | 'module-script-import-failed' | 'static-resource-error';
declare global {
    /** true = React 已挂载成功，启动守卫可以拆掉（app.tsx 写入）。 */
    interface Window { __MOXIA_BOOTED__?: boolean }
}

// 只认这几种固定形态；消息里不猜别的，也不回显原文。
const LOADING_CSS_CHUNK = 'Loading CSS chunk';
const DYNAMIC_IMPORT_FETCH = 'Failed to fetch dynamically imported module';
const DYNAMIC_IMPORT_SCRIPT = 'Importing a module script failed';
const LOADING_CHUNK_PATTERN = /Loading chunk\b[\s\S]{0,200}?\bfailed/i;
const NEXT_STATIC_PREFIX = '/_next/static/';
const SAFE_ERROR_TYPES = ['ChunkLoadError', 'TypeError', 'RangeError', 'Error'];
const UNCLASSIFIED_MESSAGE = 'unclassified-error';
// BUILD_ID 会原样出现在诊断文本里：只接受 SHA 短串或 ISO 秒级时间戳，其它（含 URL/查询串）一律降级。
const BUILD_ID_PATTERN = /^(?:[0-9a-f]{7,12}|\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})$/i;
// 已知路由 id（与 route/config.tsx 的 ROUTES 对齐）：不 import 路由模块，避免把整棵懒加载树拖进最坏路径。
const KNOWN_ROUTE_IDS = ['home', 'dashboard', 'usage', 'user', 'key', 'access-plan', 'model', 'channel',
    'redact', 'migration', 'mcp', 'prompt', 'audit', 'risk-audit', 'log', 'setting'];
let globalRecoveryInstalled = false;

// 任意对象/窗口代理的 getter 都可能抛；读失败一律当「没有」。
function readString(source: unknown, key: string): string {
    try {
        const value = (source as Record<string, unknown>)[key];
        return typeof value === 'string' ? value : '';
    } catch {
        return '';
    }
}
function reasonMessage(reason: ChunkFailureReason): string {
    if (reason === 'chunk-load-error') return 'chunk-load-failed';
    if (reason === 'static-resource-error') return 'static-resource-load-failed';
    return reason;
}
function classifyMessage(message: string): ChunkFailureReason | null {
    if (!message) return null;
    if (message.indexOf(LOADING_CSS_CHUNK) !== -1) return 'loading-css-chunk-failed';
    if (message.indexOf(DYNAMIC_IMPORT_FETCH) !== -1) return 'dynamic-import-failed';
    if (message.indexOf(DYNAMIC_IMPORT_SCRIPT) !== -1) return 'module-script-import-failed';
    if (LOADING_CHUNK_PATTERN.test(message)) return 'loading-chunk-failed';
    return null;
}
// 捕获阶段的 script/link 资源加载失败：只认同源且 /_next/static/ 前缀，别的资源不管。
function classifyResourceTarget(target: unknown): ChunkFailureReason | null {
    if (typeof window === 'undefined' || target === null || typeof target !== 'object') return null;
    try {
        const element = target as { tagName?: unknown; src?: unknown; href?: unknown };
        const tag = typeof element.tagName === 'string' ? element.tagName.toUpperCase() : '';
        if (tag !== 'SCRIPT' && tag !== 'LINK') return null;
        const raw = typeof element.src === 'string' && element.src ? element.src : element.href;
        if (typeof raw !== 'string' || !raw) return null;
        const parsed = new URL(raw, window.location.href);
        if (parsed.origin !== window.location.origin) return null;
        return parsed.pathname.startsWith(NEXT_STATIC_PREFIX) ? 'static-resource-error' : null;
    } catch {
        return null;
    }
}
// HTTP 错误（ApiError 等）无论消息长什么都先排除：避免上游回包文字冒充 chunk 失败。
function hasHttpStatus(source: object): boolean {
    // ApiError 用的是 { code: HTTP 状态码, message }（见 api/types.ts / api/client.ts），不能用 status/statusCode 才判。
    return ['status', 'statusCode', 'code'].some((key) => {
        try {
            const value = (source as Record<string, unknown>)[key];
            return typeof value === 'number' && value >= 100 && value <= 599;
        } catch {
            return false;
        }
    });
}
function classifyChunkError(error: unknown): ChunkFailureReason | null {
    if (error === null || error === undefined) return null;
    if (typeof error === 'string') return classifyMessage(error);
    if (typeof error !== 'object') return null;
    try {
        if (hasHttpStatus(error)) return null;
        const name = readString(error, 'name');
        if (name === 'AbortError' || name === 'NotAllowedError') return null;
        if (name === 'ChunkLoadError') return 'chunk-load-error';
        const byMessage = classifyMessage(readString(error, 'message'));
        if (byMessage) return byMessage;
        return classifyResourceTarget((error as { target?: unknown }).target);
    } catch {
        return null;
    }
}

/** 是否属于「静态资源/chunk 没加载到」这一类错误；普通 TypeError/RangeError/HTTP 错误一律 false。 */
export function isChunkLoadError(error: unknown): boolean {
    return classifyChunkError(error) !== null;
}

function sanitizeRouteId(routeId?: string): string {
    return typeof routeId === 'string' && KNOWN_ROUTE_IDS.indexOf(routeId) !== -1 ? routeId : '';
}
function readRecoveryRecord(storage: Storage): ChunkRecoveryRecord | null {
    // getItem 的异常不吞：账本读不到就不能继续写+刷新（由 attempt 的外层 catch 收口成 false）。
    const raw = storage.getItem(CHUNK_RECOVERY_KEY);
    if (!raw) return null;
    try {
        const parsed: unknown = JSON.parse(raw);
        const record = parsed as Partial<ChunkRecoveryRecord> | null;
        const valid = !!record && typeof record.ts === 'number' && Number.isFinite(record.ts)
            && typeof record.count === 'number' && record.count >= 0
            && typeof record.buildId === 'string' && typeof record.reason === 'string';
        return valid ? (record as ChunkRecoveryRecord) : null;
    } catch {
        return null; // 坏记录（解析失败）当作没有：后面会重新记账并读回确认。
    }
}
// 预算跨构建有效：只换 buildId 不重置窗口，否则一次发布就能无限自动刷新。
function budgetAllows(record: ChunkRecoveryRecord | null, now: number): boolean {
    return !record || record.count <= 0 || now - record.ts >= CHUNK_RECOVERY_WINDOW_MS;
}

// 唯一自动刷新入口：命中 chunk 错误、在线、存储可用、预算允许且写入读回确认后才 reload；失败一律 false。
export function attemptChunkAutoReload(error: unknown, routeId?: string): boolean {
    // routeId 只进诊断文案（buildSafeDiagnosticText）；预算记录固定 4 字段，reason 保持通用 token 便于跨路由对账。
    void routeId;
    const reason = classifyChunkError(error);
    if (!reason || typeof window === 'undefined') return false;
    try {
        if (typeof navigator !== 'undefined' && navigator.onLine === false) return false;
        // sessionStorage 的 getter 本身也可能抛：留在外层 try 里；拿不到存储就不刷新。
        const storage: Storage | null = window.sessionStorage ?? null;
        if (!storage) return false;
        const now = Date.now();
        const previous = readRecoveryRecord(storage);
        if (!budgetAllows(previous, now)) return false;
        const next: ChunkRecoveryRecord = {
            ts: now, count: (previous?.count ?? 0) + 1, buildId: BUILD_ID, reason,
        };
        storage.setItem(CHUNK_RECOVERY_KEY, JSON.stringify(next));
        const confirmed = readRecoveryRecord(storage);
        if (!confirmed || confirmed.ts !== next.ts || confirmed.count !== next.count
            || confirmed.buildId !== next.buildId || confirmed.reason !== next.reason) return false;
        window.location.reload();
        return true;
    } catch {
        return false;
    }
}

function handleChunkErrorEvent(event: Event): void {
    // ErrorEvent.error 可能是只有 name 的 ChunkLoadError（没有标准文案）；资源失败则在 target 上。
    let inner: unknown;
    try {
        inner = (event as { error?: unknown }).error;
    } catch {
        inner = undefined;
    }
    // 只选一个候选：ErrorEvent.error 优先；它被判成 HTTP 错误后不再回退到 event.message 重新分类。
    attemptChunkAutoReload(inner ?? event);
}
function handleChunkRejection(event: PromiseRejectionEvent): void {
    try {
        attemptChunkAutoReload(event.reason);
    } catch {
        // attemptChunkAutoReload 不抛；这里是最后兜底，绝不让错误冒到 window。
    }
}

/** 全局恢复：幂等安装，捕获阶段监听 error + unhandledrejection。 */
export function installGlobalChunkRecovery(): void {
    if (globalRecoveryInstalled || typeof window === 'undefined') return;
    globalRecoveryInstalled = true;
    window.addEventListener('error', handleChunkErrorEvent, true);
    window.addEventListener('unhandledrejection', handleChunkRejection);
}

// 诊断文本：只有类型/通用短消息/路由 ID/BUILD_ID/ISO 五项，值全走白名单，不拼接原始 message。
export function buildSafeDiagnosticText(input: ChunkDiagnosticsInput): string {
    const reason = classifyChunkError(input.error);
    const rawType = readString(input.error, 'name');
    const type = SAFE_ERROR_TYPES.indexOf(rawType) !== -1 ? rawType
        : reason === 'static-resource-error' ? 'ResourceError' : reason ? 'ChunkLoadError' : 'unknown';
    const message = reason ? reasonMessage(reason) : UNCLASSIFIED_MESSAGE;
    const routeId = sanitizeRouteId(input.routeId) || 'unknown';
    const buildId = BUILD_ID_PATTERN.test(BUILD_ID) ? BUILD_ID : 'unknown';
    return `type: ${type}\nmessage: ${message}\nroute: ${routeId}\nbuild: ${buildId}\nat: ${new Date().toISOString()}`;
}
