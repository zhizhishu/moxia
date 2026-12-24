import { Plus, X } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { ChannelPlanBadges } from '../ChannelPlanBadges';
import type { MappingRow } from './model-mapping';
import type { MappingCatalog } from './useModelMappingCatalog';
import type { FormContext } from './types';

type EditorProps = Pick<FormContext, 't' | 'idPrefix'> & {
    rows: MappingRow[];
    onChange: (rows: MappingRow[]) => void;
    catalog: MappingCatalog;
};

export function ModelMappingEditor({ rows, onChange, catalog, t, idPrefix }: EditorProps) {
    const update = (row: MappingRow, patch: Partial<MappingRow>) =>
        onChange(rows.map((item) => item.id === row.id ? { ...row, ...patch } : item));
    return (
        <Accordion type="single" collapsible className="w-full min-w-0 border-t border-hairline pt-4">
            <AccordionItem value="mapping" className="border-none">
                <AccordionTrigger className="min-h-11 rounded-xl px-0 py-2 text-sm font-medium text-card-foreground hover:no-underline">
                    <span className="flex min-w-0 items-center gap-2">
                        {t('modelMapping')}
                        {rows.length > 0 && <span className="rounded-full bg-primary/10 px-2 text-xs text-primary">{rows.length}</span>}
                    </span>
                </AccordionTrigger>
                <AccordionContent className="min-w-0 space-y-2 pb-0 pt-2">
                    {rows.map((row) => {
                        const info = catalog.insights.get(row.id);
                        const id = idPrefix + '-mapping-' + row.id;
                        const paused = catalog.paused || info?.warnings.includes('mapInactive');
                        return (
                            <div key={row.id} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 rounded-xl border border-border p-2 sm:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)_auto]">
                                <Input
                                    id={id + '-client'}
                                    aria-label={t('modelMappingClientName')}
                                    placeholder={t('modelMappingClientName')}
                                    className="col-span-2 min-h-11 min-w-0 text-base sm:col-span-1 sm:text-sm"
                                    value={row.client}
                                    onChange={(event) => update(row, { client: event.target.value })}
                                />
                                <span aria-hidden="true" className="hidden text-muted-foreground sm:inline">→</span>
                                <SearchableSelect
                                    id={id + '-upstream'}
                                    ariaLabel={t('modelMappingUpstreamName')}
                                    placeholder={t('modelMappingUpstreamName')}
                                    searchPlaceholder={t('modelFilterPlaceholder')}
                                    emptyText={t('modelNoSelected')}
                                    className="min-h-11 w-full min-w-0"
                                    options={catalog.options}
                                    allowCustomValue
                                    customValueLabel={(model) => t('mapCustom', { model })}
                                    value={row.upstream}
                                    onValueChange={(upstream) => update(row, { upstream })}
                                />
                                <Button type="button" variant="ghost" aria-label={t('mapRemove')}
                                    className="size-11 shrink-0 p-0 text-muted-foreground hover:text-destructive"
                                    onClick={() => onChange(rows.filter((item) => item.id !== row.id))}>
                                    <X className="size-4" />
                                </Button>
                                <button
                                    type="button" role="switch" aria-checked={row.aliasOnly}
                                    className="group col-span-2 flex min-h-11 min-w-0 items-center justify-between gap-2 rounded-lg text-left text-sm sm:col-span-4"
                                    onClick={() => update(row, { aliasOnly: !row.aliasOnly })}
                                >
                                    {t('mapOnly')}
                                    <span aria-hidden="true" className="inline-flex h-6 w-10 shrink-0 items-center rounded-full bg-muted p-1 group-aria-checked:bg-primary">
                                        <span className="size-4 rounded-full bg-background shadow-sm group-aria-checked:translate-x-4" />
                                    </span>
                                </button>
                                <div className="col-span-2 min-w-0 space-y-1 break-all text-xs leading-5 text-muted-foreground sm:col-span-4">
                                    {row.client.trim() && row.upstream.trim() && (
                                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                                            {info?.live && <ChannelPlanBadges plans={info.plans} plansLoaded />}
                                            <span>{t('mapPending', { status: info?.live ? 'live' : info?.saved === false ? 'draft' : paused ? 'paused' : 'pending' })}</span>
                                        </div>
                                    )}
                                    {info?.warnings.map((key) => (
                                        <p key={key} className={key === 'mapDuplicate' || key === 'mapCase'
                                            ? 'text-amber-700 dark:text-amber-400' : undefined}>
                                            {t(key)}
                                        </p>
                                    ))}
                                    {info?.peers.map(({ id, name, upstream, conflict }) => (
                                        <p key={id}>
                                            {t(conflict ? 'mapConflict' : 'mapPeer', { id, name, model: upstream })}
                                        </p>
                                    ))}
                                </div>
                            </div>
                        );
                    })}
                    {!rows.length && <p className="text-xs text-muted-foreground">{t('modelMappingEmpty')}</p>}
                    <Button type="button" variant="ghost" className="min-h-12 w-full text-sm"
                        onClick={() => onChange([...rows, { id: 0, client: '', upstream: '', aliasOnly: false }])}>
                        <Plus className="size-4" />{t('modelMappingAdd')}
                    </Button>
                    <div className="min-w-0 space-y-1 break-all text-xs leading-5 text-muted-foreground">
                        <p>{t('mapVisible', { models: catalog.visible.join(' · ') || '—' })}</p>
                        {catalog.hidden.length > 0 && <p>{t('mapHidden', { models: catalog.hidden.join(' · ') })}</p>}
                    </div>
                </AccordionContent>
            </AccordionItem>
        </Accordion>
    );
}
