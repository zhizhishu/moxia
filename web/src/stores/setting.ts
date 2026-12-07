import { create } from 'zustand';
import { createJSONStorage, persist } from 'zustand/middleware';
import { createSafeStorage } from '@/lib/safe-storage';

// 设置面唯一的本地存储键（当前品牌键）。键名就是持久化契约，不要在别处再写一份。
export const SETTING_STORAGE_NAME = 'moxia-settings';

export type Locale = 'zh_hans' | 'zh_hant' | 'en';

const LOCALES: readonly Locale[] = ['zh_hans', 'zh_hant', 'en'];

/**
 * 持久化数据可能是旧版本、手改过的 JSON 或别的站点残留：只认这三种语言，其余一律回落
 * zh_hans。归一化同时挂在 merge / migrate / setLocale 和 Provider 消费处，坏值到不了 Intl。
 */
export function normalizeLocale(value: unknown): Locale {
    return LOCALES.includes(value as Locale) ? (value as Locale) : 'zh_hans';
}

interface SettingState {
    locale: Locale;
    setLocale: (locale: Locale) => void;
}

// 只取持久化里认识的那个 locale；动作永远来自当前 store，不被旧 payload 覆盖。
function persistedLocale(value: unknown): Locale {
    return normalizeLocale((value as Partial<SettingState> | null | undefined)?.locale);
}

export const useSettingStore = create<SettingState>()(
    persist(
        (set) => ({
            locale: 'zh_hans',
            setLocale: (locale) => set({ locale: normalizeLocale(locale) }),
        }),
        {
            name: SETTING_STORAGE_NAME,
            // 历史数据是 version 0：升版后走 migrate，让旧 payload 也过一遍归一化。
            version: 1,
            storage: createJSONStorage<Pick<SettingState, 'locale'>>(createSafeStorage),
            // migrate 只产出去掉动作后的持久化形状，不再靠 as SettingState 硬塞函数字段。
            migrate: (persisted) => ({ locale: persistedLocale(persisted) }),
            merge: (persisted, current) => ({ ...current, locale: persistedLocale(persisted) }),
        }
    )
);
