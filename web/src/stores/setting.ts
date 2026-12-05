import { create } from 'zustand';
import { createJSONStorage, persist, type PersistStorage } from 'zustand/middleware';

// 设置面唯一的本地存储键（当前品牌键）。键名就是持久化契约，不要在别处再写一份。
export const SETTING_STORAGE_NAME = 'moxia-settings';

export type Locale = 'zh_hans' | 'zh_hant' | 'en';

interface SettingState {
    locale: Locale;
    setLocale: (locale: Locale) => void;
}

/**
 * 没有可用 localStorage 时的替身：设置只留在本次会话（SSR / 隐私模式 / 存储被策略禁用）。
 * persist 需要一个真实的 storage 对象；给它 undefined / null 只会在服务端渲染时报 unavailable。
 */
const MEMORY_ONLY_STORAGE: PersistStorage<SettingState> = {
    getItem: () => null,
    setItem: () => {},
    removeItem: () => {},
};

/**
 * persist 用的 localStorage：每一次读写都包 try/catch。
 * - SSR（没有 window）用内存替身，不碰浏览器存储，模块在哪个环境导入都不会抛错；
 * - 隐私模式 / 被策略禁用时，连 window.localStorage 这个 getter 都可能抛错，
 *   createJSONStorage 内部会捕获并返回 undefined，这里同样退回内存替身；
 * - 配额满（隐私模式常见）时 setItem 抛 QuotaExceededError：一次写盘失败只应该让
 *   这次的改动不落盘，不能把设置页炸掉——本次会话内的设置照常生效。
 */
function settingStorage(): PersistStorage<SettingState> {
    if (typeof window === 'undefined') return MEMORY_ONLY_STORAGE;
    const jsonStorage = createJSONStorage<SettingState>(() => localStorage);
    if (!jsonStorage) return MEMORY_ONLY_STORAGE;
    return {
        getItem: (name) => {
            try {
                return jsonStorage.getItem(name);
            } catch {
                return null;
            }
        },
        setItem: (name, value) => {
            try {
                jsonStorage.setItem(name, value);
            } catch {
                // 配额满 / 只读 / 被禁用：本次不落盘。
            }
        },
        removeItem: (name) => {
            try {
                jsonStorage.removeItem(name);
            } catch {
                // 同上。
            }
        },
    };
}

export const useSettingStore = create<SettingState>()(
    persist(
        (set) => ({
            locale: 'zh_hans',
            setLocale: (locale) => set({ locale }),
        }),
        {
            name: SETTING_STORAGE_NAME,
            storage: settingStorage(),
        }
    )
);
