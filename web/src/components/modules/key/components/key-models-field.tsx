'use client';

import { useMemo, useState } from 'react';
import { Loader2, Search } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyModels } from '@/api/endpoints/apikey';
import { cn } from '@/lib/utils';
import { CheckMark, HelpTip, Seg } from '@/components/modules/user/components/ui-bits';

/**
 * 「这把 Key 能用哪些模型」（从 key-drawer 原样抽出来，只为了给抽屉瘦身）：
 * 全部 = 不限；只限 = 在下面的清单里勾。可选清单按 ownerID 那个人的方案实时拉
 * （ownerID 为空 = 自己的；管理员给别人建 Key 时传对方 id）。
 */
export function ModelsField({ ownerID, mode, models, onMode, onModels }: {
    ownerID?: number; mode: 'all' | 'only'; models: string[]; onMode: (m: 'all' | 'only') => void; onModels: (m: string[]) => void;
}) {
    const t = useTranslations('keys.drawer');
    const { data: available = [], isLoading } = useAPIKeyModels(ownerID, { enabled: mode === 'only' });
    const [q, setQ] = useState('');
    const list = useMemo(() => {
        // 已选但现在列表里没有的（下线了 / 换了人）也列出来，方便取消。
        const extra = models.filter((m) => !available.includes(m));
        return [...extra, ...available].filter((m) => !q.trim() || m.toLowerCase().includes(q.trim().toLowerCase()));
    }, [available, models, q]);
    const toggle = (m: string) => onModels(models.includes(m) ? models.filter((x) => x !== m) : [...models, m]);
    return (
        <section className="rounded-2xl bg-surface-region p-4" data-slot="region">
            <div className="mb-2 flex min-w-0 items-center justify-between gap-2">
                <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('models')}<HelpTip content={t('modelsTip')} /></h4>
                <Seg glide size="sm" value={mode} onChange={onMode} options={[{ value: 'all', label: t('modelsAll') }, { value: 'only', label: t('modelsOnly') }]} />
            </div>
            {mode === 'all' ? (
                <div className="text-xs text-muted-foreground">{t('modelsAllHint')}</div>
            ) : (
                <div>
                    <div className="flex items-center gap-2">
                        <label className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-lg border border-input bg-background px-2 text-xs max-sm:min-h-11">
                            <Search className="size-3.5 shrink-0 text-muted-foreground" />
                            <input value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('modelsSearch')} className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground" />
                        </label>
                        <span className="shrink-0 text-xs text-muted-foreground">{t('modelsPicked', { n: models.length })}</span>
                        {models.length > 0 && <button type="button" className="shrink-0 text-xs text-primary hover:underline" onClick={() => onModels([])}>{t('modelsClear')}</button>}
                    </div>
                    <div className="mt-2 max-h-64 overflow-y-auto rounded-xl border border-border/70">
                        {isLoading ? (
                            <div className="flex justify-center py-6 text-muted-foreground"><Loader2 className="size-4 animate-spin" /></div>
                        ) : list.length === 0 ? (
                            <div className="px-3 py-6 text-center text-xs text-muted-foreground">{available.length === 0 ? t('modelsNone') : t('modelsNoMatch')}</div>
                        ) : list.map((m) => {
                            const on = models.includes(m);
                            const gone = !available.includes(m);
                            return (
                                <button key={m} type="button" data-compact="true" onClick={() => toggle(m)} className={cn('flex w-full items-center gap-2 border-b border-border/50 px-3 py-1.5 text-left text-sm last:border-b-0 hover:bg-muted/50', on && 'bg-primary/5')}>
                                    <CheckMark checked={on} />
                                    <span className="min-w-0 flex-1 truncate font-mono text-xs">{m}</span>
                                    {gone && <span className="shrink-0 text-[11px] text-amber-700 dark:text-amber-400">{t('modelGone')}</span>}
                                </button>
                            );
                        })}
                    </div>
                    <div className="mt-1.5 text-xs text-muted-foreground">{t('modelsOnlyHint')}</div>
                </div>
            )}
        </section>
    );
}
