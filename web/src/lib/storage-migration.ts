// 浏览器本地存储的「旧品牌键 → moxia 键」迁移。
//
// 只处理下面这张精确清单里的键（旧 octopus-settings、octopus.log.*、octopus.audit.*），
// 绝不按前缀遍历或批量删除：`auth-storage` 等无关键、用户真实 Key 的原文副本一律不碰。
//
// 规则（保守优先）：
// - 目标键已经设了值 → 目标优先（哪怕是坏 JSON），旧键原样留着，不覆盖、不删除、也不拿来兜底。
// - 读目标键本身失败（存储异常）→ 当作「状态未知」：不复制、不删除、不用旧值冒充目标值。
// - 旧键有值且目标键确实为空 → 先按该键的已知形状校验，复制到目标键，回读完全一致才删旧键。
// - 坏 JSON / 形状不认识 / 存储不可用 / 配额写不进 → 什么都不删，旧值保留。
// - 没有 window（SSR / 单测）→ 一律返回 null 或空结果，不抛错。

export type StorageArea = 'local' | 'session';

/** 浏览器 Storage 的最小接口：只用到这三个方法，便于单测注入假实现。 */
export interface RawStorage {
    getItem(key: string): string | null;
    setItem(key: string, value: string): void;
    removeItem(key: string): void;
}

export interface StorageKeyPair {
    area: StorageArea;
    legacy: string;
    current: string;
    /** persist/store 的值是 JSON：坏 JSON 或形状不认识都不搬迁。 */
    json: boolean;
}

// ---- 键名：单一出处，其它模块从这里引用/再导出 ----
export const SETTING_STORAGE_NAME = 'moxia-settings';
export const LEGACY_SETTING_STORAGE_NAME = 'octopus-settings';
export const LOG_AUTO_REFRESH_STORAGE_KEY = 'moxia.log.autoRefresh';
export const LEGACY_LOG_AUTO_REFRESH_STORAGE_KEY = 'octopus.log.autoRefresh';
export const LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY = 'moxia.log.liveActivityCollapsed';
export const LEGACY_LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY = 'octopus.log.liveActivityCollapsed';
export const AUDIT_OPEN_JOB_STORAGE_KEY = 'moxia.audit.openJob';
export const LEGACY_AUDIT_OPEN_JOB_STORAGE_KEY = 'octopus.audit.openJob';
export const AUDIT_OPEN_RESULT_STORAGE_KEY = 'moxia.audit.openResult';
export const LEGACY_AUDIT_OPEN_RESULT_STORAGE_KEY = 'octopus.audit.openResult';

/** 迁移清单：只有这里列出的键会被读取、复制或删除。 */
export const STORAGE_KEY_PAIRS: readonly StorageKeyPair[] = [
    { area: 'local', legacy: LEGACY_SETTING_STORAGE_NAME, current: SETTING_STORAGE_NAME, json: true },
    { area: 'local', legacy: LEGACY_LOG_AUTO_REFRESH_STORAGE_KEY, current: LOG_AUTO_REFRESH_STORAGE_KEY, json: false },
    { area: 'local', legacy: LEGACY_LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY, current: LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY, json: false },
    { area: 'session', legacy: LEGACY_AUDIT_OPEN_JOB_STORAGE_KEY, current: AUDIT_OPEN_JOB_STORAGE_KEY, json: false },
    { area: 'session', legacy: LEGACY_AUDIT_OPEN_RESULT_STORAGE_KEY, current: AUDIT_OPEN_RESULT_STORAGE_KEY, json: false },
];

export type MigrationOutcome =
    /** 已复制并回读一致，旧键已删。 */
    | 'migrated'
    /** 目标键已有值（可能无效）：目标优先，旧键连读都不读。 */
    | 'destination-set'
    /** 目标键确实为空、旧键也没有。 */
    | 'no-legacy'
    /** 旧键有值但形状不认识：不搬、不删，避免把无效数据当设置搬过去。 */
    | 'invalid-legacy'
    /** 写目标或回读失败（配额满等）：旧值保留。 */
    | 'copy-failed'
    /** 存储不可用，或读目标键就抛错（目标是否有值未知）：一律不复制、不删除。 */
    | 'unavailable';

export interface MigrationResult extends StorageKeyPair {
    outcome: MigrationOutcome;
}

export interface MigrationStores {
    local?: RawStorage | null;
    session?: RawStorage | null;
}

/** 读结果必须区分「读到 null（确实没有）」和「读失败（状态未知）」。 */
type ReadResult = { ok: true; value: string | null } | { ok: false };

function resolveStorage(area: StorageArea, override?: RawStorage | null): RawStorage | null {
    if (override !== undefined) return override;
    if (typeof window === 'undefined') return null;
    try {
        return area === 'local' ? window.localStorage : window.sessionStorage;
    } catch {
        // 隐私模式 / 被策略禁用时访问 getter 本身就可能抛错。
        return null;
    }
}

function readValue(storage: RawStorage, key: string): ReadResult {
    try {
        return { ok: true, value: storage.getItem(key) };
    } catch {
        return { ok: false };
    }
}

/**
 * 唯一的 persist 值形状校验（读写、迁移、适配器共用这一份）：
 * `{ state: {...} }`，state 必须是非空、非数组的对象；`state: null` / `state: []` / 缺 state 都不算。
 */
export function parsePersistedSettingsValue<T = Record<string, unknown>>(raw: string | null): PersistedStorageValue<T> | null {
    if (raw === null) return null;
    let parsed: unknown;
    try {
        parsed = JSON.parse(raw);
    } catch {
        return null;
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
    if (!Object.hasOwn(parsed, 'state')) return null;
    const state = (parsed as { state: unknown }).state;
    if (!state || typeof state !== 'object' || Array.isArray(state)) return null;
    return parsed as PersistedStorageValue<T>;
}

/** 迁移清单用的形状判定（与适配器共用同一函数，不另写一份）。 */
export function isValidPersistedState(raw: string): boolean {
    return parsePersistedSettingsValue(raw) !== null;
}

function isPositiveIntString(raw: string): boolean {
    const value = raw.trim();
    return /^\d+$/.test(value) && Number(value) > 0;
}

/**
 * 每个已知旧键只认它历史上真正写过的形状。签名不认识的值不迁移（旧值保留），
 * 免得把同名的无关数据当用户设置搬走。
 */
const LEGACY_VALUE_VALIDATORS: Record<string, (raw: string) => boolean> = {
    [LEGACY_SETTING_STORAGE_NAME]: isValidPersistedState,
    // 旧版下拉存过 5s/10s/30s，现在是 on/off 两档。
    [LEGACY_LOG_AUTO_REFRESH_STORAGE_KEY]: (raw) => ['live', 'off', '5s', '10s', '30s'].includes(raw.trim()),
    [LEGACY_LIVE_ACTIVITY_COLLAPSED_STORAGE_KEY]: (raw) => raw.trim() === '0' || raw.trim() === '1',
    [LEGACY_AUDIT_OPEN_JOB_STORAGE_KEY]: isPositiveIntString,
    [LEGACY_AUDIT_OPEN_RESULT_STORAGE_KEY]: isPositiveIntString,
};

export function isValidLegacyValue(legacyKey: string, raw: string): boolean {
    const validate = LEGACY_VALUE_VALIDATORS[legacyKey];
    // 清单里没登记的键一律不迁移（白名单缺失时宁可不搬）。
    return validate ? validate(raw) : false;
}

/** 单个键迁移：目标优先；复制 + 回读一致后才删旧键；任何失败都不删旧值。 */
function migratePair(pair: StorageKeyPair, storage: RawStorage): MigrationOutcome {
    const existing = readValue(storage, pair.current);
    // 读目标失败 = 不知道有没有值：不复制、不删除，等下次再试。
    if (!existing.ok) return 'unavailable';
    if (existing.value !== null) return 'destination-set';
    const legacy = readValue(storage, pair.legacy);
    if (!legacy.ok) return 'unavailable';
    const legacyValue = legacy.value;
    if (legacyValue === null) return 'no-legacy';
    if (!isValidLegacyValue(pair.legacy, legacyValue)) return 'invalid-legacy';
    try {
        storage.setItem(pair.current, legacyValue);
    } catch {
        // 配额满 / 只读：旧值保留，本次不迁移。
        return 'copy-failed';
    }
    const readback = readValue(storage, pair.current);
    if (!readback.ok || readback.value !== legacyValue) return 'copy-failed';
    try {
        storage.removeItem(pair.legacy);
    } catch {
        // 删不掉旧键无害：目标键已就位，下次走「目标优先」不会再动它。
    }
    return 'migrated';
}

function pairFor(area: StorageArea, current: string, legacy: string): StorageKeyPair {
    return { area, current, legacy, json: false };
}

/**
 * 把清单里所有已知键迁移一遍。可重复调用（幂等）；返回每个键的处理结果。
 * 只读/写清单内的键，不遍历 storage。
 */
export function migrateKnownStorage(stores: MigrationStores = {}): MigrationResult[] {
    const results: MigrationResult[] = [];
    for (const pair of STORAGE_KEY_PAIRS) {
        const override = pair.area === 'local' ? stores.local : stores.session;
        const storage = resolveStorage(pair.area, override);
        if (!storage) {
            results.push({ ...pair, outcome: 'unavailable' });
            continue;
        }
        results.push({ ...pair, outcome: migratePair(pair, storage) });
    }
    return results;
}

let bootstrapRan = false;

/**
 * 模块导入期的一次性引导（不是 useEffect）：在 store 首次水合前把清单里的旧键搬好。
 * SSR 下直接返回空结果且不占位，到了浏览器还能正常跑一次。
 */
export function bootstrapStorageMigration(): MigrationResult[] {
    if (typeof window === 'undefined') return [];
    if (bootstrapRan) return [];
    bootstrapRan = true;
    return migrateKnownStorage();
}

/**
 * 读取「当前键优先、旧键兜底」的值：目标键没值时才顺手迁移旧值。
 * 目标键读失败时不拿旧值冒充（返回 null，调用方用默认值）；两处都没有也返回 null。
 */
export function readMigratedValue(area: StorageArea, current: string, legacy: string, storage?: RawStorage | null): string | null {
    const raw = resolveStorage(area, storage);
    if (!raw) return null;
    const existing = readValue(raw, current);
    if (!existing.ok) return null;
    if (existing.value !== null) return existing.value;
    const legacyRead = readValue(raw, legacy);
    if (!legacyRead.ok || legacyRead.value === null) return null;
    const outcome = migratePair(pairFor(area, current, legacy), raw);
    if (outcome === 'migrated') {
        const migrated = readValue(raw, current);
        return migrated.ok && migrated.value !== null ? migrated.value : legacyRead.value;
    }
    // 复制失败（配额等）也让本次读到旧值，用户设置不会因为升级而丢；
    // 形状不认识的旧值不当成当前值（不回落），'destination-set' / 'unavailable' 也不猜。
    if (outcome === 'copy-failed') return legacyRead.value;
    return null;
}

/** 写当前键；写成功才清旧键。返回是否写成功（false = 只影响本次会话）。 */
export function writeMigratedValue(area: StorageArea, current: string, legacy: string, value: string, storage?: RawStorage | null): boolean {
    const raw = resolveStorage(area, storage);
    if (!raw) return false;
    try {
        raw.setItem(current, value);
    } catch {
        return false;
    }
    try {
        raw.removeItem(legacy);
    } catch {
        // 旧键残留无害：目标是「当前键优先」。
    }
    return true;
}

/** 两个键一起删（只删这两个确切键，不扫前缀）。 */
export function removeMigratedValue(area: StorageArea, current: string, legacy: string, storage?: RawStorage | null): void {
    const raw = resolveStorage(area, storage);
    if (!raw) return;
    for (const key of [current, legacy]) {
        try {
            raw.removeItem(key);
        } catch {
            // 忽略：删不掉也不影响读取（当前键为空时旧值会再被读一次）。
        }
    }
}

/** zustand persist 的 StorageValue 形状（只用到 state / version）。 */
export interface PersistedStorageValue<T> {
    state: T;
    version?: number;
}

export interface LegacyAwarePersistStorage<T> {
    getItem(name: string): PersistedStorageValue<T> | null;
    setItem(name: string, value: PersistedStorageValue<T>): void;
    removeItem(name: string): void;
}

/**
 * persist 用的存储适配器：读当前键，没有才认旧键（顺手迁移），写当前键并清旧键。
 *
 * 顺序无关：即使引导迁移还没跑（或上次失败），这里读到的仍是用户原来的值。
 * 形状只有一份标准（parsePersistedSettingsValue）：
 * - 目标键「有值但形状不对」= 目标已设置 → 返回 null 用默认值，不回落旧值；
 * - 旧键形状不对 → 不搬、不删、也不拿来兜底（否则等于把无效数据当设置用）；
 * - 仅当复制因配额失败时本次才用旧值（用户设置不会因为升级而丢）。
 */
export function createLegacyAwarePersistStorage<T>(
    currentName: string = SETTING_STORAGE_NAME,
    legacyName: string = LEGACY_SETTING_STORAGE_NAME,
    storage?: RawStorage | null,
): LegacyAwarePersistStorage<T> {
    const isPrimary = (name: string) => name === currentName || name === legacyName;
    return {
        getItem(name) {
            const raw = resolveStorage('local', storage);
            if (!raw) return null;
            if (!isPrimary(name)) {
                const direct = readValue(raw, name);
                return direct.ok ? parsePersistedSettingsValue<T>(direct.value) : null;
            }
            const existing = readValue(raw, currentName);
            // 读失败：目标状态未知，不回落到旧值。
            if (!existing.ok) return null;
            if (existing.value !== null) return parsePersistedSettingsValue<T>(existing.value);
            const legacyRead = readValue(raw, legacyName);
            if (!legacyRead.ok || legacyRead.value === null) return null;
            const fromLegacy = parsePersistedSettingsValue<T>(legacyRead.value);
            // 坏 JSON / 形状不对：不搬、不删，本次用默认值（不从无效旧值回落）。
            if (!fromLegacy) return null;
            const outcome = migratePair({ area: 'local', legacy: legacyName, current: currentName, json: true }, raw);
            if (outcome === 'copy-failed') return fromLegacy;
            if (outcome !== 'migrated') return null;
            const migrated = readValue(raw, currentName);
            const parsed = migrated.ok ? parsePersistedSettingsValue<T>(migrated.value) : null;
            return parsed ?? (migrated.ok ? null : fromLegacy);
        },
        setItem(name, value) {
            const raw = resolveStorage('local', storage);
            if (!raw) return;
            const target = isPrimary(name) ? currentName : name;
            let serialized: string;
            try {
                serialized = JSON.stringify(value);
            } catch {
                return;
            }
            try {
                raw.setItem(target, serialized);
            } catch {
                // 配额满：保留旧值，本次不落盘。
                return;
            }
            if (target === currentName) {
                try {
                    raw.removeItem(legacyName);
                } catch {
                    // 忽略。
                }
            }
        },
        removeItem(name) {
            const raw = resolveStorage('local', storage);
            if (!raw) return;
            const target = isPrimary(name) ? currentName : name;
            for (const key of target === currentName ? [currentName, legacyName] : [target]) {
                try {
                    raw.removeItem(key);
                } catch {
                    // 忽略。
                }
            }
        },
    };
}
