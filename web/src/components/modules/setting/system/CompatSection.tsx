import { KeyRound } from 'lucide-react';
import { Switch } from '@/components/ui/switch';
import { SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

/**
 * 旧品牌 API Key 兼容（legacy_octopus_key_compat，后端默认开）。
 *
 * 只影响 relay 是否接受历史上 sk-octopus- 前缀的 Key：Key 原文、已存的值和复制出去的
 * 内容都不改写；关掉只是让新请求不再接受旧前缀 Key，不迁移、不删除任何 Key。
 */
export function renderCompatSection(context: SystemContext) {
    const { t, className, legacyOctopusKeyCompat, handleLegacyOctopusKeyCompatChange } = context;
    const compatCard = (
        <SystemCard key="compat" icon={KeyRound} title={t('legacyKeyCompat.title')} className={className}>
            <p className="-mt-3 text-xs leading-5 text-muted-foreground">{t('legacyKeyCompat.hint')}</p>
            <div className="flex items-center justify-between gap-4">
                <span className="min-w-0 text-sm font-medium">{t('legacyKeyCompat.enabled')}</span>
                <Switch
                    checked={legacyOctopusKeyCompat}
                    onCheckedChange={handleLegacyOctopusKeyCompatChange}
                    aria-label={t('legacyKeyCompat.enabled')}
                    className="shrink-0"
                />
            </div>
            <p className="-mt-3 text-xs leading-5 text-muted-foreground">{t('legacyKeyCompat.disabledNote')}</p>
        </SystemCard>
    );
    return { compatCard };
}
