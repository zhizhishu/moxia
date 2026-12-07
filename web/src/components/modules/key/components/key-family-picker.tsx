'use client';

import { Check } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { cn } from '@/lib/utils';
import { HelpTip, Seg, chip, chipOn } from '@/components/modules/user/components/ui-bits';
import { KEY_FAMILIES, type KeyFamily } from '../lib/key-filters';
import { useFamilyLabel } from './bits';

export type KeyFamilyMode = 'all' | 'allowlist';

/**
 * 「能用的协议」：先选模式，只有白名单才展开四个协议胶囊。
 * 全部协议 = 不限制（保存时发空数组 endpoint_families，以后新加的协议也自动能用）；
 * 只限这些 = 白名单，至少留一个；四个全勾上仍然是白名单，不会悄悄变成「不限制」。
 * unknown = 库里认不出的写法：后端会拒掉整把 Key，原样提示，不自动补齐也不扩成「全部」。
 * legacySnapshot = 老版本只能写三个的那种快照：只加一句柔和的说明，不改清单本身。
 * 只有真换了模式 / 真改了勾选才回调；没动过的配置一个字段都不写回（见 lib/key-save.ts）。
 */
export function KeyFamilyPicker({ mode, families, unknown, legacySnapshot, onChange }: {
    mode: KeyFamilyMode;
    families: KeyFamily[];
    unknown: string[];
    legacySnapshot?: boolean;
    onChange: (next: { mode: KeyFamilyMode; families: KeyFamily[] }) => void;
}) {
    const t = useTranslations('keys.drawer');
    const tt = useTranslations('keys.table');
    const famLabel = useFamilyLabel();
    const allowlist = mode === 'allowlist';
    const toggle = (family: KeyFamily) => {
        const next = families.includes(family) ? families.filter((x) => x !== family) : [...families, family];
        // 白名单至少留一个：勾到只剩最后一个时，那一个点不动。
        if (next.length === 0) return;
        onChange({ mode, families: KEY_FAMILIES.filter((f) => next.includes(f)) });
    };
    return (
        <section className="rounded-2xl border border-border/70 p-4">
            <div className="mb-2 flex min-w-0 flex-wrap items-center justify-between gap-2">
                <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('families')}<HelpTip content={t('familiesTip')} /></h4>
                <Seg
                    size="sm"
                    value={mode}
                    options={[{ value: 'all', label: t('familyModeAll') }, { value: 'allowlist', label: t('familyModeAllowlist') }]}
                    onChange={(next) => { if (next !== mode) onChange({ mode: next, families }); }}
                />
            </div>
            {allowlist ? (
                <>
                    <div className="grid grid-cols-2 gap-2">
                        {KEY_FAMILIES.map((family) => {
                            const on = families.includes(family);
                            return (
                                <button
                                    key={family}
                                    type="button"
                                    aria-pressed={on}
                                    disabled={on && families.length === 1}
                                    onClick={() => toggle(family)}
                                    title={t(`familyPath.${family}`)}
                                    className={cn(chip, 'h-9 min-w-0 px-3 max-sm:min-h-11', on && chipOn)}
                                >
                                    {on && <Check className="size-3.5 shrink-0" />}<span className="min-w-0 truncate">{famLabel(family)}</span>
                                </button>
                            );
                        })}
                    </div>
                    <div className="mt-1.5 text-xs text-muted-foreground">{t('familyModeAllowlistHint')}</div>
                </>
            ) : (
                <div className="text-xs text-muted-foreground">{t('familyModeAllHint')}</div>
            )}
            {unknown.length > 0 && (
                <div className="mt-2 flex flex-wrap items-center gap-1 rounded-lg bg-muted/60 px-2 py-1 text-xs text-muted-foreground">
                    <span>{t('familyUnknownWarn')}</span>
                    {unknown.map((raw) => <span key={raw} className="font-mono">{raw || '—'}</span>)}
                </div>
            )}
            {legacySnapshot && <div className="mt-1 text-xs text-muted-foreground">{tt('legacyScopeTip')}</div>}
        </section>
    );
}
