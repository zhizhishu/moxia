import { useEffect, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Check, Eye, EyeOff, Loader2, RefreshCw, Sparkles, X } from 'lucide-react';
import { ChannelType } from '@/api/endpoints/channel';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';
import { PreviewKeyActions } from './form/KeyDecodeActions';
import { normalizeBaseUrlForChannelType } from './form/helpers';
import { maskChannelKey, type PasteDraft, type PasteIssue } from './import-parser';
import type { PasteRowRuntime } from './usePasteImport';

export type PasteDraftPatch = Partial<Omit<PasteDraft, 'id' | 'revision'>>;

export type PastePreviewRowProps = {
    draft: PasteDraft;
    runtime: PasteRowRuntime;
    busy: boolean;
    targetName?: string;
    inheritedModels?: string[];
    onPatch: (patch: PasteDraftPatch) => void;
    onRemove: () => void;
    onFetchModels: () => void;
    onSelectAllCandidates: () => void;
    onToggleCandidate: (model: string) => void;
    onRefresh: () => void;
};

const TYPE_OPTIONS = [
    { value: ChannelType.OpenAIChat, label: 'typeOpenAIChat' },
    { value: ChannelType.OpenAIResponse, label: 'typeOpenAIResponse' },
    { value: ChannelType.Anthropic, label: 'typeAnthropic' },
    { value: ChannelType.Gemini, label: 'typeGemini' },
    { value: ChannelType.OpenAIEmbedding, label: 'typeOpenAIEmbedding' },
    { value: ChannelType.CustomOpenAIChat, label: 'typeCustomOpenAIChat' },
    { value: ChannelType.SystemOne, label: 'typeSystemOne' },
    { value: ChannelType.OpenAIDecisions, label: 'typeOpenAIDecisions' },
    { value: ChannelType.OpenAIModeration, label: 'typeOpenAIModeration' },
] as const;
const STATUS_LABEL: Record<string, string> = { idle: 'statusIdle', queued: 'statusQueued', submitting: 'statusSubmitting', done: 'statusDone', failed: 'statusFailed', unknown: 'statusUnknown' };

function statusTone(status: string, skipped: boolean) {
    if (skipped) return 'border-border bg-muted text-muted-foreground';
    if (status === 'done') return 'border-primary/40 bg-primary/10 text-primary';
    if (status === 'failed') return 'border-destructive/40 bg-destructive/10 text-destructive';
    if (status === 'unknown') return 'border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300';
    return 'border-border text-muted-foreground';
}
const issueTone = (issue: PasteIssue) => (issue.level === 'error' ? 'text-destructive' : 'text-amber-700 dark:text-amber-300');

export function PastePreviewRow({
    draft, runtime, busy, targetName, inheritedModels, onPatch, onRemove, onFetchModels, onSelectAllCandidates, onToggleCandidate, onRefresh,
}: PastePreviewRowProps) {
    const t = useTranslations('channel.quickImport');
    const tf = useTranslations('channel.form');
    const [revealed, setRevealed] = useState(false);
    const [modelInput, setModelInput] = useState('');

    const status = runtime.submitStatus;
    const skipped = runtime.submitAction === 'skipped';
    const isUpdate = draft.targetChannelId !== undefined;
    const editLocked = busy || skipped || status === 'submitting' || status === 'queued' || status === 'done' || status === 'unknown';
    const deleteLocked = busy || skipped || status === 'done' || status === 'unknown';
    const fetching = runtime.fetchStatus === 'loading';
    const keys = draft.keys;
    const keyIndex = Math.min(Math.max(draft.probeKeyIndex, 0), Math.max(keys.length - 1, 0));
    const activeKey = keys[keyIndex] ?? '';
    const hasKey = activeKey.trim().length > 0;
    const selected = draft.selectedModels;
    const candidates = draft.discoveredModels;
    const inherited = inheritedModels ?? [];
    const unselected = candidates.filter((model) => !selected.includes(model));
    const resultNote = runtime.submitAction === 'created' || runtime.submitAction === 'updated'
        ? t(runtime.submitAction === 'updated' ? 'updatedChannel' : 'createdChannel', { id: runtime.createdChannelId ?? draft.targetChannelId ?? 0 })
        : '';

    useEffect(() => {
        if (!revealed) return;
        const hide = () => setRevealed(false);
        const onVisibility = () => { if (document.visibilityState === 'hidden') hide(); };
        window.addEventListener('blur', hide);
        document.addEventListener('visibilitychange', onVisibility);
        return () => { window.removeEventListener('blur', hide); document.removeEventListener('visibilitychange', onVisibility); };
    }, [revealed]);

    const handleRowBlur = (event: React.FocusEvent<HTMLDivElement>) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setRevealed(false);
    };
    const addModel = () => {
        const name = modelInput.trim();
        if (!name || selected.includes(name)) return;
        onPatch({ selectedModels: [...selected, name] }); setModelInput('');
    };

    return (
        <div className="min-w-0 rounded-xl border border-border bg-background/60 p-3" onBlur={handleRowBlur}>
            <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="text-xs text-muted-foreground">{t('rowSource', { lines: draft.sourceLines.join(', ') })}</span>
                    <Badge variant="outline" className="text-xs">
                        {draft.protocolInferred ? t('inferredBadge') : t('explicitBadge')}
                    </Badge>
                    <Badge variant="outline" className={cn('text-xs', statusTone(status, skipped))}>
                        {skipped ? t('skippedRow') : t(STATUS_LABEL[status])}
                    </Badge>
                </div>
                <Button
                    type="button" variant="ghost" size="icon-sm" data-compact="true" aria-label={t('removeRow')} title={t('removeRow')}
                    disabled={deleteLocked} onClick={onRemove} className="text-muted-foreground hover:text-destructive max-sm:min-h-0 max-sm:min-w-0"
                >
                    <X className="size-4" />
                </Button>
            </div>

            {isUpdate && draft.targetChannelId != null && (
                <div className="mt-2 flex flex-wrap items-center gap-2 rounded-lg border border-primary/30 bg-primary/5 px-2 py-1">
                    <Badge variant="outline" className="text-xs border-primary/40 bg-primary/10 text-primary">
                        {t('updateTarget', { id: draft.targetChannelId, name: targetName ?? draft.name })}
                    </Badge>
                    <span className="min-w-0 text-xs text-muted-foreground">{t('updateTargetHint')}</span>
                    <span className="text-xs text-muted-foreground">{t('inheritedModels', { count: inherited.length })}</span>
                    {!editLocked && (
                        <Button
                            type="button" variant="ghost" size="sm" data-compact="true"
                            onClick={() => onPatch({ targetChannelId: undefined, nameSource: 'generated' })}
                            className="h-6 max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {t('createInstead')}
                        </Button>
                    )}
                </div>
            )}

            <div className="mt-2 grid min-w-0 gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,10rem)]">
                <div className="min-w-0 space-y-1">
                    <label htmlFor={`paste-name-${draft.id}`} className="text-xs text-muted-foreground">{tf('name')}</label>
                    <Input
                        id={`paste-name-${draft.id}`}
                        value={draft.name}
                        disabled={editLocked}
                        onChange={(event) => onPatch({ name: event.target.value, nameSource: 'explicit' })}
                        className="h-8 min-w-0 rounded-lg text-xs"
                    />
                </div>
                <div className="min-w-0 space-y-1">
                    <span className="text-xs text-muted-foreground">{tf('type')}</span>
                    <Select value={String(draft.type)} disabled={editLocked || isUpdate} onValueChange={(value) => onPatch({ type: Number(value) as ChannelType, protocolInferred: false })}>
                        <SelectTrigger size="sm" className="w-full" aria-label={tf('type')}><SelectValue /></SelectTrigger>
                        <SelectContent>
                            {TYPE_OPTIONS.map((option) => (
                                <SelectItem key={option.value} value={String(option.value)}>{tf(option.label)}</SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </div>
            </div>

            {!isUpdate && draft.issues.some((issue) => issue.field === 'name' && issue.level === 'warning') && (
                <p className="mt-1 text-xs text-amber-700 dark:text-amber-300">{t('renameNeeded')}</p>
            )}

            <div className="mt-1 min-w-0">
                <Input
                    value={draft.baseUrl} disabled={editLocked || isUpdate} placeholder={tf('baseUrlUrl')} aria-label={tf('baseUrlUrl')}
                    onChange={(event) => onPatch({ baseUrl: event.target.value })}
                    onBlur={() => { const next = normalizeBaseUrlForChannelType(draft.type, draft.baseUrl); if (next !== draft.baseUrl) onPatch({ baseUrl: next }); }}
                    className="h-8 min-w-0 rounded-lg font-mono text-xs"
                />
            </div>

            <div className="mt-2 rounded-lg border border-border/60 bg-muted/20 p-2">
                {!hasKey ? (
                    <span className="text-xs text-amber-700 dark:text-amber-300">{t('keysMissing')}</span>
                ) : (
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="min-w-0 truncate font-mono text-xs text-foreground">
                            {revealed ? activeKey : maskChannelKey(activeKey)}
                        </span>
                        <Button
                            type="button" variant="ghost" size="icon-sm" data-compact="true"
                            aria-label={revealed ? t('hideKey') : t('revealKey')} aria-pressed={revealed}
                            onClick={() => setRevealed((value) => !value)} className="text-muted-foreground max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {revealed ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
                        </Button>
                        <PreviewKeyActions keys={keys} index={keyIndex} originalKeys={draft.originalKeys} disabled={editLocked} onPatch={onPatch} />
                        {keys.length > 1 && (
                            <>
                                <span className="text-xs text-muted-foreground">{t('keyCount', { count: keys.length })}</span>
                                <Select
                                    value={String(keyIndex)}
                                    disabled={editLocked}
                                    onValueChange={(value) => onPatch({ probeKeyIndex: Number(value) })}
                                >
                                    <SelectTrigger size="sm" className="w-auto" aria-label={t('probeKey')}>
                                        <SelectValue />
                                    </SelectTrigger>
                                    <SelectContent>
                                        {keys.map((key, index) => (
                                            <SelectItem key={`${draft.id}-probe-${index}`} value={String(index)}>#{index + 1}</SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                                <span className="min-w-0 text-xs text-amber-700 dark:text-amber-300">
                                    {t('probeUnverified', { count: keys.length - 1 })}
                                </span>
                            </>
                        )}
                    </div>
                )}
            </div>

            {isUpdate ? (
                <div className="mt-2 flex flex-wrap items-center gap-1 rounded-lg border border-border/60 bg-muted/20 p-2">
                    {inherited.length === 0 ? <span className="text-xs text-muted-foreground">{tf('modelNoSelected')}</span>
                        : inherited.map((model) => <Badge key={`${draft.id}-inherited-${model}`} variant="outline" className="font-mono text-xs">{model}</Badge>)}
                </div>
            ) : (
                <>
                    <div className="mt-2 flex flex-wrap items-center gap-1">
                        {selected.length === 0 && <span className="text-xs text-muted-foreground">{tf('modelNoSelected')}</span>}
                        {selected.map((model) => (
                            <span
                                key={`${draft.id}-selected-${model}`}
                                className="inline-flex max-w-full min-w-0 items-center gap-1 rounded-full border border-border bg-background px-2 py-1 text-xs text-foreground"
                            >
                                <span className="min-w-0 truncate">{model}</span>
                                {!editLocked && (
                                    <button
                                        type="button" data-compact="true" aria-label={t('removeModel', { name: model })}
                                        onClick={() => onPatch({ selectedModels: selected.filter((item) => item !== model) })}
                                        className="rounded-full p-1 text-muted-foreground hover:text-destructive"
                                    >
                                        <X className="size-3" />
                                    </button>
                                )}
                            </span>
                        ))}
                    </div>

                    <div className="mt-2 flex flex-wrap items-center gap-2">
                        <Input
                            value={modelInput}
                            disabled={editLocked}
                            onChange={(event) => setModelInput(event.target.value)}
                            onKeyDown={(event) => {
                                if (event.key === 'Enter') {
                                    event.preventDefault();
                                    addModel();
                                }
                            }}
                            placeholder={t('modelInputPlaceholder')}
                            aria-label={t('modelInputPlaceholder')}
                            className="h-8 min-w-0 flex-1 rounded-lg text-xs"
                        />
                        <Button
                            type="button" variant="outline" size="sm" data-compact="true"
                            disabled={editLocked || !modelInput.trim()} onClick={addModel}
                            className="h-8 max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {t('addModel')}
                        </Button>
                        <Button
                            type="button" variant="outline" size="sm" data-compact="true"
                            disabled={fetching || editLocked} onClick={onFetchModels}
                            className="h-8 max-sm:min-h-0 max-sm:min-w-0"
                        >
                            {fetching ? <Loader2 className="size-4 animate-spin" /> : <Sparkles className="size-4" />}
                            {fetching ? t('fetchingModels') : t('fetchModels')}
                        </Button>
                    </div>
                    <p className="mt-1 text-xs leading-relaxed text-muted-foreground">{t('manualModelHint')}</p>

                    {candidates.length > 0 && (
                        <div className="mt-2 rounded-lg border border-border/60 bg-muted/20 p-2">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                                <span className="text-xs font-medium text-foreground">{t('modelCandidates')}</span>
                                <Button
                                    type="button" variant="ghost" size="sm" data-compact="true"
                                    disabled={editLocked || unselected.length === 0} onClick={onSelectAllCandidates}
                                    className="h-6 max-sm:min-h-0 max-sm:min-w-0"
                                >
                                    {t('selectAllCandidates', { count: unselected.length })}
                                </Button>
                            </div>
                            <p className="mt-1 text-xs text-muted-foreground">{t('candidateOptIn')}</p>
                            <div className="mt-1 flex flex-wrap gap-1">
                                {candidates.map((model) => {
                                    const active = selected.includes(model);
                                    return (
                                        <button
                                            key={`${draft.id}-candidate-${model}`}
                                            type="button" data-compact="true" aria-pressed={active}
                                            disabled={editLocked} onClick={() => onToggleCandidate(model)}
                                            className={cn(
                                                'inline-flex max-w-full min-w-0 items-center gap-1 rounded-full border px-2 py-1 text-xs',
                                                active
                                                    ? 'border-primary/40 bg-primary/10 text-foreground'
                                                    : 'border-border bg-background text-muted-foreground hover:text-foreground'
                                            )}
                                        >
                                            {active && <Check className="size-3" />}
                                            <span className="min-w-0 truncate">{model}</span>
                                        </button>
                                    );
                                })}
                            </div>
                        </div>
                    )}
                    {runtime.fetchStatus === 'error' && (
                        <p className="mt-1 text-xs text-destructive">{runtime.fetchError || t('modelsFailed')}</p>
                    )}
                    {runtime.fetchStatus === 'loaded' && candidates.length === 0 && (
                        <p className="mt-1 text-xs text-muted-foreground">{t('modelsEmpty')}</p>
                    )}
                </>
            )}

            {draft.issues.length > 0 && (
                <ul className="mt-2 space-y-1">
                    {draft.issues.map((issue, index) => (
                        <li key={`${draft.id}-issue-${index}`} className={cn('text-xs leading-relaxed', issueTone(issue))}>
                            {issue.message || t('issueFallback')}
                        </li>
                    ))}
                </ul>
            )}

            {status === 'unknown' && (
                <div className="mt-2 flex flex-wrap items-center gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2 py-1 text-xs text-amber-700 dark:text-amber-300">
                    <span className="min-w-0">{t('refreshHint')}</span>
                    <Button type="button" variant="outline" size="sm" data-compact="true" onClick={onRefresh} className="h-6 max-sm:min-h-0 max-sm:min-w-0">
                        <RefreshCw className="size-4" />
                        {t('refreshChannels')}
                    </Button>
                </div>
            )}
            {runtime.submitError && (
                <p className={cn('mt-1 text-xs leading-relaxed', status === 'unknown' ? 'text-amber-700 dark:text-amber-300' : 'text-destructive')}>
                    {runtime.submitError}
                </p>
            )}
            {resultNote && <p className="mt-1 text-xs leading-relaxed text-primary">{resultNote}</p>}
        </div>
    );
}
