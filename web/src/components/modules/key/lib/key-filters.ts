// API Key 列表的状态 / 搜索 / 筛选 / 计数，和 Key 的遮挡显示。
// 后端 /apikey/list 一次给全部（而且带完整 Key，别的客户端依赖这个形状），这些都在前端做。

import { DEFAULT_EXPIRE_TIME, toExpireAt } from './expire';

export const KEY_FAMILIES = ['openai-compatible', 'anthropic', 'gemini', 'video'] as const;
export type KeyFamily = typeof KEY_FAMILIES[number];

/**
 * 跟后端鉴权中间件同一套判断，顺序也一样：
 * 停用 → 过期（expire_at > 0 且早于现在）→ 用完（上限 > 0 且累计花费超过上限）→ 能用。
 */
export type KeyStatus = 'ok' | 'off' | 'expired' | 'used_up';
export type KeyStatusTab = 'all' | KeyStatus;
export const KEY_STATUS_TABS: KeyStatusTab[] = ['all', 'ok', 'off', 'expired', 'used_up'];

export interface FilterableKey {
    id: number;
    name: string;
    api_key: string;
    user_id?: number;
    enabled: boolean;
    expire_at?: number;
    max_cost?: number;
    supported_models?: string;
    endpoint_families?: unknown;
    endpoint_scopes?: unknown;
    allowed_endpoint_families?: unknown;
    endpoint_family_scopes?: unknown;
    access_plan_ids?: number[];
    access_plans?: Array<{ id: number }>;
    default_access_plan_id?: number;
}

export interface KeyFilters {
    status: KeyStatusTab;
    search: string;
    owners: number[];
    plans: number[];
    families: KeyFamily[];
}

export const EMPTY_KEY_FILTERS: KeyFilters = { status: 'all', search: '', owners: [], plans: [], families: [] };

export function keyStatus(key: Pick<FilterableKey, 'enabled' | 'expire_at' | 'max_cost'>, spent: number, nowSec: number): KeyStatus {
    if (!key.enabled) return 'off';
    if ((key.expire_at ?? 0) > 0 && (key.expire_at as number) < nowSec) return 'expired';
    // 与后端一致：花到上限（等于也算）就拒绝。
    if ((key.max_cost ?? 0) > 0 && (key.max_cost as number) <= spent) return 'used_up';
    return 'ok';
}

/** 当前签发的 Key 前缀 */
export const CURRENT_KEY_PREFIX = 'sk-moxia-';

/** sk-moxia-UbS2…Hm4q → sk-…Hm4q。只用于显示，复制按钮复制完整 Key。 */
export function maskKey(key: string | undefined | null): string {
    const k = String(key ?? '');
    if (k.length <= 8) return k ? `${k.slice(0, 2)}…` : '';
    const prefix = k.startsWith('sk-') ? 'sk-' : k.slice(0, 3);
    return `${prefix}…${k.slice(-4)}`;
}

/** 代码块里用：前缀多留一点，看得出是哪把，中间用 • 盖住。 */
export function maskKeyLong(key: string | undefined | null): string {
    const k = String(key ?? '');
    if (k.length <= 16) return maskKey(k);
    return `${k.slice(0, 15)}••••${k.slice(-4)}`;
}

/** 协议名的写法归一：和后端 model.NormalizeAPIKeyEndpointFamily 同一套别名；认不出返回 null。 */
function normalizeFamilyToken(raw: unknown): KeyFamily | null {
    const v = String(raw ?? '').trim().toLowerCase();
    if (v === 'openai-compatible' || v === 'openai' || v === 'openai_compatible') return 'openai-compatible';
    if (v === 'anthropic' || v === 'claude' || v === 'anthropic/claude') return 'anthropic';
    if (v === 'gemini') return 'gemini';
    if (v === 'video' || v === 'videos') return 'video';
    return null;
}

/**
 * 存的原始值 → 条目。**先把「没配」和「有内容」分开**：
 *  - 没配：缺省 / null / 空数组 / 空白字符串——后端存 nil = 不限制；
 *  - 有内容：非空数组逐项取，非空字符串按逗号分，其余非空标量当成一个条目。
 * 条目只 trim、不丢空项：`['']`、`['  ']`、`[null]` 都是「有内容但认不出」，后端会拒掉整把 Key，
 * 前端不能把它们当成没配、更不能读成「不限制」。
 */
function familyTokens(raw: unknown): { configured: boolean; entries: string[] } {
    if (Array.isArray(raw)) {
        return raw.length === 0 ? { configured: false, entries: [] } : { configured: true, entries: raw.map((item) => String(item ?? '').trim()) };
    }
    if (typeof raw === 'string') {
        return raw.trim() === '' ? { configured: false, entries: [] } : { configured: true, entries: raw.split(',').map((item) => item.trim()) };
    }
    if (raw == null) return { configured: false, entries: [] };
    return { configured: true, entries: [String(raw).trim()] };
}

/** 老版本只写得出这三个：那时还没有 video，所以这种快照不自动补第四个。 */
const LEGACY_FAMILY_SNAPSHOT: KeyFamily[] = ['openai-compatible', 'anthropic', 'gemini'];

interface KeyFamilyConfig {
    /** 认得出的协议，按 KEY_FAMILIES 顺序；invalid 时是空数组（绝不补齐成「全部」）。 */
    families: KeyFamily[];
    /** 认不出的原始写法（后端会因为它们拒掉整把 Key 的转发）。 */
    unknown: string[];
    /** 正好是老版本那三个（openai-compatible / anthropic / gemini，没有 video）：照原样显示，不扩成四个。 */
    isLegacySnapshot: boolean;
}

/**
 * 一把 Key 的协议配置状态：
 *  - all       = 不限制：**真的没配**（缺省 / null / 空数组 / 空白字符串），全部协议，以后新加的也算；
 *  - allowlist = 白名单：只放行 families（四个全列出来也还是白名单，不是「不限制」）；
 *  - invalid   = 有内容但一条都认不出（包括 [''] / [null] / ['  ']）：不能当「不限制」放开，
 *                families 故意是空数组，认不出的原始条目进 unknown。
 */
export type KeyFamilyConfigState =
    | (KeyFamilyConfig & { mode: 'all' })
    | (KeyFamilyConfig & { mode: 'allowlist' })
    | (KeyFamilyConfig & { mode: 'invalid' });

export function inspectKeyFamilies(key: Partial<FilterableKey> | undefined | null): KeyFamilyConfigState {
    const { configured, entries } = familyTokens(key?.endpoint_families);
    if (!configured) return { mode: 'all', families: [...KEY_FAMILIES], unknown: [], isLegacySnapshot: false };
    const picked = new Set<KeyFamily>();
    const unknown: string[] = [];
    for (const token of entries) {
        const family = normalizeFamilyToken(token);
        if (family) picked.add(family);
        else if (!unknown.some((seen) => seen.toLowerCase() === token.toLowerCase())) unknown.push(token);
    }
    const families = KEY_FAMILIES.filter((f) => picked.has(f));
    if (families.length === 0) return { mode: 'invalid', families: [], unknown, isLegacySnapshot: false };
    const isLegacySnapshot = unknown.length === 0
        && families.length === LEGACY_FAMILY_SNAPSHOT.length
        && LEGACY_FAMILY_SNAPSHOT.every((f) => families.includes(f));
    return { mode: 'allowlist', families, unknown, isLegacySnapshot };
}

/**
 * 允许的协议（筛选 / 只读展示共用）：真的没配 = 全部；一条都认不出 = 空数组——不能当「全部」放开。
 * 现在的字段只要**有内容**就只认它（哪怕认不出），绝不退回旧字段或「全部」；
 * 只有现在的字段没配时，才兼容旧字段名（endpoint_scopes 等）。
 */
export function keyFamilies(key: Partial<FilterableKey> | undefined | null): KeyFamily[] {
    if (familyTokens(key?.endpoint_families).configured) {
        return inspectKeyFamilies({ endpoint_families: key?.endpoint_families }).families;
    }
    const legacy = [key?.endpoint_scopes, key?.allowed_endpoint_families, key?.endpoint_family_scopes].find((v) => familyTokens(v).configured);
    if (legacy === undefined) return [...KEY_FAMILIES];
    return inspectKeyFamilies({ endpoint_families: legacy }).families;
}

export function isAllFamilies(families: readonly string[]) {
    return KEY_FAMILIES.every((f) => families.includes(f));
}

/** 限定的模型；空数组 = 不限（全部模型，以后新加的也算）。 */
export function keyModels(key: Pick<FilterableKey, 'supported_models'> | undefined | null): string[] {
    return String(key?.supported_models ?? '').split(',').map((m) => m.trim()).filter(Boolean);
}

export function keyPlanIDs(key: Pick<FilterableKey, 'access_plan_ids' | 'access_plans'>): number[] {
    if (key.access_plan_ids && key.access_plan_ids.length > 0) return key.access_plan_ids;
    return (key.access_plans ?? []).map((p) => p.id);
}

function matchesSearch(key: FilterableKey, q: string, ownerName: (id?: number) => string) {
    if (!q) return true;
    const needle = q.trim().toLowerCase();
    if (!needle) return true;
    if (needle.startsWith('#') && String(key.id) === needle.slice(1)) return true;
    if (key.name.toLowerCase().includes(needle)) return true;
    if (ownerName(key.user_id).toLowerCase().includes(needle)) return true;
    // 只认 Key 的末尾（列表上看得到的就是末 4 位），免得粘一段完整 Key 进来也能当搜索用；完整 Key 也能搜到。
    const k = key.api_key.toLowerCase();
    return k.endsWith(needle) || (needle.length >= 12 && k.includes(needle));
}

function matchesFacets(key: FilterableKey, f: KeyFilters) {
    if (f.owners.length > 0 && !f.owners.includes(key.user_id ?? 0)) return false;
    if (f.plans.length > 0 && !keyPlanIDs(key).some((id) => f.plans.includes(id))) return false;
    if (f.families.length > 0) {
        const fam = keyFamilies(key);
        if (!f.families.every((x) => fam.includes(x))) return false;
    }
    return true;
}

export function filterKeys<T extends FilterableKey>(keys: T[], f: KeyFilters, spentOf: (id: number) => number, nowSec: number, ownerName: (id?: number) => string = () => ''): T[] {
    return keys.filter((k) => matchesSearch(k, f.search, ownerName)
        && matchesFacets(k, f)
        && (f.status === 'all' || keyStatus(k, spentOf(k.id), nowSec) === f.status));
}

/** 状态页签上的数字：按搜索和其他筛选算，不按当前页签算（切页签数字不跳）。 */
export function keyStatusCounts(keys: FilterableKey[], f: KeyFilters, spentOf: (id: number) => number, nowSec: number, ownerName: (id?: number) => string = () => ''): Record<KeyStatusTab, number> {
    const out: Record<KeyStatusTab, number> = { all: 0, ok: 0, off: 0, expired: 0, used_up: 0 };
    for (const k of keys) {
        if (!matchesSearch(k, f.search, ownerName) || !matchesFacets(k, f)) continue;
        out.all += 1;
        out[keyStatus(k, spentOf(k.id), nowSec)] += 1;
    }
    return out;
}

/** 已用 / 上限：0 上限 = 不限。pct 给进度条，到 80% 算快用完。 */
export function spendState(spent: number, cap: number | undefined) {
    const c = cap ?? 0;
    if (c <= 0) return { limited: false as const, pct: 0, left: 0, level: 'ok' as const };
    const pct = Math.min(100, (Math.max(0, spent) / c) * 100);
    const level = spent >= c ? ('over' as const) : pct >= 80 ? ('near' as const) : ('ok' as const);
    return { limited: true as const, pct, left: Math.max(0, c - spent), level };
}

/** 已用百分比的文字：0 → '0%'；不足 0.01% 给下限写法；10 以下两位小数，其余一位（100 → '100%'）。 */
export function formatSpendPct(pct: number): string {
    if (!Number.isFinite(pct) || pct <= 0) return '0%';
    if (pct >= 100) return '100%';
    if (pct < 0.01) return '<0.01%';
    return pct < 10 ? `${pct.toFixed(2)}%` : `${pct.toFixed(1)}%`;
}

const DAY = 24 * 60 * 60;

/** 有效期显示：永久 / 还剩 N 天（不到 1 天按 1 天）/ 过期 N 天。 */
export function expiryState(expireAt: number | undefined, nowSec: number): { kind: 'forever' } | { kind: 'left'; days: number; soon: boolean } | { kind: 'past'; days: number } {
    const e = expireAt ?? 0;
    if (e <= 0) return { kind: 'forever' };
    if (e < nowSec) return { kind: 'past', days: Math.max(1, Math.floor((nowSec - e) / DAY)) };
    const days = Math.max(1, Math.ceil((e - nowSec) / DAY));
    return { kind: 'left', days, soon: days <= 3 };
}

/** 抽屉里「+1 / +30 / +90 天」：从今天往后数 N 天，那天 23:59（本机时区）。和这一组按钮哪个对得上就亮哪个。 */
export function expireAfterDays(days: number, nowSec: number): number {
    const now = new Date(nowSec * 1000);
    return toExpireAt(new Date(now.getFullYear(), now.getMonth(), now.getDate() + days), DEFAULT_EXPIRE_TIME);
}

export function matchExpirePreset(expireAt: number | undefined, presets: number[], nowSec: number): number | null {
    const e = expireAt ?? 0;
    if (e <= 0) return 0;
    for (const d of presets) if (expireAfterDays(d, nowSec) === e) return d;
    return null;
}

/** <input type="datetime-local"> 的值（本机时区）↔ Unix 秒。 */
export function unixToLocalInput(ts: number | undefined): string {
    if (!ts) return '';
    const d = new Date(ts * 1000);
    const p = (n: number) => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function localInputToUnix(value: string): number {
    const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(value);
    if (!m) return 0;
    const [, y, mo, d, h, mi] = m.map(Number);
    return Math.floor(new Date(y, mo - 1, d, h, mi, 0).getTime() / 1000);
}

/** 输入框里的钱：只留数字和一个小数点，最多 6 位小数。 */
export function normalizeMoneyInput(input: string): string {
    const cleaned = input.replace(/[^\d.]/g, '');
    const [intPart, ...rest] = cleaned.split('.');
    return rest.length > 0 ? `${intPart}.${rest.join('').slice(0, 6)}` : intPart;
}
