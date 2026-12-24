'use client';

import { useId, useMemo, useState } from 'react';
import { ChevronDown, Loader2, Search } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { useAPIKeyModels } from '@/api/endpoints/apikey';
import { cn } from '@/lib/utils';
import { useIsMobile } from '@/hooks/useIsMobile';
import { CheckMark, HelpTip, Seg } from '@/components/modules/user/components/ui-bits';

const PREVIEW_COUNT = 8;

/**
 * 「这把 Key 能用哪些模型」（从 key-drawer 原样抽出来，只为了给抽屉瘦身）：
 * 全部 = 不限；只限 = 在下面的清单里勾。可选清单按 ownerID 那个人的方案实时拉
 * （ownerID 为空 = 自己的；管理员给别人建 Key 时传对方 id）。
 */
export function ModelsField({ ownerID, mode, models, onMode, onModels }: {
    ownerID?: number; mode: 'all' | 'only'; models: string[]; onMode: (m: 'all' | 'only') => void; onModels: (m: string[]) => void;
}) {
    const t = useTranslations('keys.drawer');
    const table = useTranslations('keys.table');
    const mobile = useIsMobile();
    const listID = useId();
    const [expanded, setExpanded] = useState(false);
    const { data: available = [], isLoading } = useAPIKeyModels(ownerID, { enabled: mode === 'only' });
    const [q, setQ] = useState('');
    const live = useMemo(() => new Set(available), [available]);
    const chosen = useMemo(() => new Set(models), [models]);
    const list = useMemo(() => {
        // 下线的已选项仍能找到、取消。先搜完整集合，再截手机预览。
        const query = q.trim().toLowerCase();
        return [...Array.from(chosen).filter((m) => !live.has(m)), ...live]
            .filter((m) => !query || m.toLowerCase().includes(query));
    }, [live, chosen, q]);
    const collapsible = mobile && list.length > PREVIEW_COUNT;
    const visible = collapsible && !expanded ? list.slice(0, PREVIEW_COUNT) : list;
    const toggle = (m: string) => onModels(models.includes(m) ? models.filter((x) => x !== m) : [...models, m]);
    return (
        <section className="min-w-0 rounded-2xl bg-surface-region p-4" data-slot="region">
            <div className="mb-2 flex min-w-0 flex-wrap items-center justify-between gap-2">
                <h4 className="flex min-w-0 items-center gap-1 text-sm font-semibold">{t('models')}<HelpTip content={t('modelsTip')} /></h4>
                <Seg glide size="sm" value={mode} onChange={onMode} options={[{ value: 'all', label: t('modelsAll') }, { value: 'only', label: t('modelsOnly') }]} />
            </div>
            {mode === 'all' ? (
                <div className="text-xs text-muted-foreground">{t('modelsAllHint')}</div>
            ) : (
                <div>
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <label className="flex h-11 min-w-0 basis-full items-center gap-2 rounded-lg border border-input bg-background px-2 md:h-8 md:flex-1">
                            <Search className="size-3.5 shrink-0 text-muted-foreground" />
                            <input type="search" aria-label={t('modelsSearch')} value={q} onChange={(e) => { setQ(e.target.value); setExpanded(false); }} placeholder={t('modelsSearch')} className="h-full min-h-0 min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground md:text-xs" />
                        </label>
                        <span className="shrink-0 text-xs text-muted-foreground">{t('modelsPicked', { n: models.length })}</span>
                        {models.length > 0 && <button type="button" className="shrink-0 text-xs text-primary hover:underline" onClick={() => onModels([])}>{t('modelsClear')}</button>}
                        {!isLoading && collapsible && (
                            <button type="button" aria-controls={listID} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
                                className="ml-auto inline-flex min-h-11 items-center gap-1 text-xs text-primary">
                                {!expanded && <span>{PREVIEW_COUNT} /</span>}{table('nModels', { n: list.length })}<ChevronDown aria-hidden className={cn('size-4', expanded && 'rotate-180')} />
                            </button>
                        )}
                    </div>
                    <div id={listID} className="mt-2 min-w-0 md:max-h-64 md:overflow-y-auto md:rounded-xl md:border md:border-border/70">
                        {isLoading ? (
                            <div className="flex justify-center py-6 text-muted-foreground"><Loader2 className="size-4 animate-spin" /></div>
                        ) : list.length === 0 ? (
                            <div className="px-3 py-6 text-center text-xs text-muted-foreground">{live.size === 0 && chosen.size === 0 ? t('modelsNone') : t('modelsNoMatch')}</div>
                        ) : visible.map((m) => {
                            const on = chosen.has(m);
                            const gone = !live.has(m);
                            return (
                                <button key={m} type="button" aria-pressed={on} data-compact="true" onClick={() => toggle(m)} className={cn('flex w-full min-w-0 items-center gap-2 border-b border-border/50 px-2 py-1.5 text-left text-sm last:border-b-0 hover:bg-muted/50 max-md:min-h-11 md:px-3', on && 'bg-primary/5')}>
                                    <CheckMark checked={on} />
                                    <span className="min-w-0 flex-1 font-mono text-xs [overflow-wrap:anywhere] md:truncate">{m}</span>
                                    {gone && <span className="max-w-[40%] text-[11px] text-amber-700 dark:text-amber-400">{t('modelGone')}</span>}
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
