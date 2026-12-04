import { create } from 'zustand';
import { persist } from 'zustand/middleware';
import {
    LEGACY_SETTING_STORAGE_NAME,
    SETTING_STORAGE_NAME,
    bootstrapStorageMigration,
    createLegacyAwarePersistStorage,
} from '../lib/storage-migration';

export type Locale = 'zh_hans' | 'zh_hant' | 'en';

interface SettingState {
    locale: Locale;
    setLocale: (locale: Locale) => void;
}

// 旧品牌 octopus-settings → moxia-settings：在模块导入期先搬一次（persist 的水合同样发生在
// 导入期，不能等任何 useEffect）；读取再由适配器兜底，两边的先后顺序不影响结果。
bootstrapStorageMigration();

export const useSettingStore = create<SettingState>()(
    persist(
        (set) => ({
            locale: 'zh_hans',
            setLocale: (locale) => set({ locale }),
        }),
        {
            name: SETTING_STORAGE_NAME,
            storage: createLegacyAwarePersistStorage<SettingState>(SETTING_STORAGE_NAME, LEGACY_SETTING_STORAGE_NAME),
        }
    )
);
