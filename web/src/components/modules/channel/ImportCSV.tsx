import { useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronDown, ClipboardPaste, FileSpreadsheet, HelpCircle, Loader2, RefreshCw, Sparkles, Upload } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import { getApiErrorMessage } from '@/api/error-message';
import { useImportChannelCSV, type ChannelCSVImportResult } from '@/api/endpoints/channel';
import { getSelectedChannelModels } from './channel-utils';
import { validateDraft, type PasteDraft } from './import-parser';
import { usePasteImport, type PasteRowRuntime } from './usePasteImport';
import { CSVKeyImportButton } from './form/KeyDecodeActions';
import { PastePreviewRow } from './PastePreviewRow';

const SAMPLE_CSV = `type,name,baseURL,apiKey,supportedModels,defaultTestModel
openai,OpenAI GPT,https://api.openai.com/v1,sk-xxx,gpt-4|gpt-3.5-turbo,gpt-4
anthropic,Anthropic Claude,https://api.anthropic.com,claude-xxx,claude-3-opus|claude-3-sonnet,claude-3-opus
deepseek,DeepSeek AI,https://api.deepseek.com,sk-xxx,deepseek-chat|deepseek-coder,deepseek-chat
deepseek_anthropic,DeepSeek Anthropic,https://api.deepseek.com/anthropic,sk-xxx,deepseek-chat|deepseek-coder,deepseek-chat`;

export type ChannelImportCSVProps = {
    onPrefillDraft?: (draft: PasteDraft) => void;
    debianProfileId?: number;
};

const PREVIEW_ROWS = 5;
const IDLE_RUNTIME: PasteRowRuntime = { submitStatus: 'idle', fetchStatus: 'idle' };
const TAB_CLASS = 'inline-flex h-8 max-sm:h-11 min-w-0 items-center gap-2 rounded-md border border-transparent px-2 text-xs font-medium leading-none transition-colors';

export function ChannelImportCSV({ onPrefillDraft, debianProfileId }: ChannelImportCSVProps = {}) {
    const inputRef = useRef<HTMLInputElement | null>(null);
    const t = useTranslations('channel.importCSV');
    const td = useTranslations('channel.keyDecode');
    const tq = useTranslations('channel.quickImport');
    const importCSV = useImportChannelCSV();
    const paste = usePasteImport({ debianProfileId });
    const [tab, setTab] = useState<'paste' | 'csv'>('paste');
    const [file, setFile] = useState<File | null>(null);
    const [replaceKey, setReplaceKey] = useState(false);
    const [result, setResult] = useState<ChannelCSVImportResult | null>(null);
    const [showHelp, setShowHelp] = useState(false);
    const [showAllRows, setShowAllRows] = useState(false);
    const [clipboardNotice, setClipboardNotice] = useState('');
    const [refreshError, setRefreshError] = useState('');

    const handleImport = async (file: File) => {
        try {
            const data = await importCSV.mutateAsync({ file, replaceKey });
            setResult(data);
            toast.success(t('done', { created: data.created, updated: data.updated, failed: data.failed }));
            if (inputRef.current) inputRef.current.value = '';
            setFile(null);
        } catch (error) {
            // 后端/网络错误统一翻成一句人话；不再把原始 Error.message 直接摊给用户。
            toast.error(getApiErrorMessage(error));
        }
    };

    const failedRows = result?.rows.filter((row) => row.action === 'failed') ?? [];

    // 剪贴板被拒/不可用只落行内软提示（带 Ctrl/⌘+V），绝不弹错误框。
    const handleReadClipboard = async () => {
        try {
            const { fallbackReason } = await paste.readFromClipboard();
            const apple = typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/.test(navigator.userAgent);
            setClipboardNotice(fallbackReason ? tq('clipboardDenied', { shortcut: apple ? '⌘V' : 'Ctrl+V' }) : '');
        } catch {
            setClipboardNotice(tq('clipboardDenied', { shortcut: 'Ctrl+V' }));
        }
    };
    const handleRefresh = async () => {
        setRefreshError('');
        try { await paste.refreshChannelList(); } catch { setRefreshError(tq('refreshFailed')); }
    };

    const drafts = paste.drafts;
    const readyCount = drafts.filter((draft) => paste.isRowReady(draft)).length;
    const busy = paste.isSubmitting;
    const singleDraft = drafts.length === 1 ? drafts[0] : undefined;
    const visibleRows = showAllRows ? drafts : drafts.slice(0, PREVIEW_ROWS);
    const primaryLabel = singleDraft
        ? (singleDraft.targetChannelId !== undefined ? tq('updateKeys') : tq('directCreate'))
        : paste.summary.readyUpdateCount > 0
            ? tq('submitBatchMixed', { create: paste.summary.readyCreateCount, update: paste.summary.readyUpdateCount })
            : tq('submitBatchCreate', { count: paste.summary.readyCreateCount });
    const singleMissingModel = singleDraft !== undefined && singleDraft.targetChannelId === undefined && singleDraft.selectedModels.length === 0;
    const primaryHint = singleMissingModel ? tq('missingModelHint') : readyCount === 0 ? tq('nothingReady') : undefined;

    return (
        <section className="mb-5 overflow-hidden rounded-2xl border border-dashed border-primary/30 bg-gradient-to-br from-primary/8 via-card to-accent/8 p-4">
            <div className="flex items-start gap-3">
                <div className="rounded-2xl bg-primary/10 p-2 text-primary">
                    <FileSpreadsheet className="size-5" />
                </div>
                <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <h3 className="text-sm font-semibold text-card-foreground">{tq('title')}</h3>
                        {tab === 'csv' && (
                            <button
                                type="button"
                                onClick={() => setShowHelp(!showHelp)}
                                className="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-muted-foreground hover:text-foreground hover:bg-muted/50 transition-colors"
                            >
                                <HelpCircle className="size-3" />
                                <span>{t('help')}</span>
                                <ChevronDown className={cn('size-3 transition-transform duration-200', showHelp && 'rotate-180')} />
                            </button>
                        )}
                    </div>

                    <div className="mt-2 flex flex-wrap items-center gap-1 rounded-lg border border-border/60 bg-muted/30 p-1" role="tablist" aria-label={tq('title')}>
                        <button
                            type="button" role="tab" id="channel-import-tab-paste"
                            aria-selected={tab === 'paste'} aria-controls="channel-import-panel-paste"
                            onClick={() => setTab('paste')}
                            className={cn(TAB_CLASS, tab === 'paste'
                                ? 'border-border bg-background text-foreground shadow-xs'
                                : 'text-muted-foreground hover:bg-muted/70 hover:text-foreground')}
                        >
                            <ClipboardPaste className="size-4" />
                            <span className="min-w-0 truncate">{tq('tabPaste')}</span>
                        </button>
                        <button
                            type="button" role="tab" id="channel-import-tab-csv"
                            aria-selected={tab === 'csv'} aria-controls="channel-import-panel-csv"
                            onClick={() => setTab('csv')}
                            className={cn(TAB_CLASS, tab === 'csv'
                                ? 'border-border bg-background text-foreground shadow-xs'
                                : 'text-muted-foreground hover:bg-muted/70 hover:text-foreground')}
                        >
                            <FileSpreadsheet className="size-4" />
                            <span className="min-w-0 truncate">{tq('tabCsv')}</span>
                        </button>
                    </div>

                    {tab === 'paste' && (
                        <div id="channel-import-panel-paste" role="tabpanel" aria-labelledby="channel-import-tab-paste" className="mt-3 space-y-3">
                            <div className="space-y-2">
                                <div className="flex flex-wrap items-center gap-2">
                                    <Button
                                        type="button" variant="outline" size="sm"
                                        disabled={busy} onClick={() => { void handleReadClipboard(); }}
                                    >
                                        <ClipboardPaste className="size-4" />
                                        {tq('readClipboard')}
                                    </Button>
                                    <Button
                                        type="button" size="sm"
                                        disabled={busy || !paste.rawText.trim()}
                                        onClick={() => { paste.parseNow(); setShowAllRows(false); }}
                                    >
                                        <Sparkles className="size-4" />
                                        {drafts.length > 0 || paste.parseFormat ? tq('reparse') : tq('parse')}
                                    </Button>
                                    {(paste.rawText.length > 0 || drafts.length > 0) && (
                                        <Button
                                            type="button" variant="ghost" size="sm"
                                            disabled={busy}
                                            onClick={() => { paste.clearAll(); setShowAllRows(false); setClipboardNotice(''); }}
                                        >
                                            {tq('clear')}
                                        </Button>
                                    )}
                                </div>
                                <textarea
                                    value={paste.rawText}
                                    onChange={(event) => { paste.setRawText(event.target.value); setClipboardNotice(''); }}
                                    placeholder={tq('pastePlaceholder')}
                                    aria-label={tq('tabPaste')}
                                    spellCheck={false}
                                    rows={6}
                                    disabled={busy}
                                    className="min-h-32 w-full min-w-0 rounded-xl border border-input bg-background px-3 py-2 font-mono text-xs leading-relaxed text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                                />
                                <p className="text-xs leading-relaxed text-muted-foreground">{tq('pasteHint')}</p>
                                {clipboardNotice && (
                                    <p className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-700 dark:text-amber-300">
                                        <span className="max-sm:hidden">{clipboardNotice}</span>
                                        <span className="sm:hidden">{tq('clipboardMobile')}</span>
                                    </p>
                                )}
                                {paste.textChangedSinceParse && paste.hasEditedPreview ? (
                                    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-700 dark:text-amber-300">
                                        <span className="min-w-0">{tq('staleEdited')}</span>
                                        <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => { paste.parseNow(); setShowAllRows(false); }}>
                                            {tq('reparse')}
                                        </Button>
                                    </div>
                                ) : paste.textChangedSinceParse ? (
                                    <p className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-700 dark:text-amber-300">{tq('staleText')}</p>
                                ) : null}
                            </div>

                            {(paste.parseFormat || paste.parseErrors.length > 0 || paste.duplicateKeysRemoved > 0) && (
                                <p className="text-xs text-muted-foreground">
                                    {paste.parseFormat && tq('parseFormat', { format: paste.parseFormat })}
                                    {paste.duplicateKeysRemoved > 0 && ` · ${tq('duplicateRemoved', { count: paste.duplicateKeysRemoved })}`}
                                    {paste.parseErrors.length > 0 && ` · ${tq('parseErrorCount', { count: paste.parseErrors.length })}`}
                                    {[...new Set(paste.parseErrors.map((e) => e.keyIssue))].map((issue) => issue && <span key={issue}> · {td(issue)}</span>)}
                                </p>
                            )}

                            {drafts.length > 0 && (
                                <div className="rounded-xl border border-border bg-muted/20 px-3 py-2 text-xs">
                                    <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
                                        <span className="font-medium text-foreground">
                                            {tq('summaryLine', {
                                                total: paste.summary.total,
                                                ready: paste.summary.readyCreateCount + paste.summary.readyUpdateCount,
                                                missing: paste.summary.missingModelCount,
                                            })}
                                        </span>
                                        {paste.summary.blockedCount > 0 && <span>{tq('sumBlocked', { count: paste.summary.blockedCount })}</span>}
                                        {paste.summary.failedCount > 0 && <span className="text-destructive">{tq('sumFailed', { count: paste.summary.failedCount })}</span>}
                                        {paste.summary.unknownCount > 0 && (
                                            <span className="text-amber-700 dark:text-amber-300">{tq('sumUnknown', { count: paste.summary.unknownCount })}</span>
                                        )}
                                    </div>
                                    {paste.summary.missingModelCount > 0 && (
                                        <div className="mt-2 flex flex-wrap items-center gap-2">
                                            <p className="min-w-0 text-muted-foreground">{tq('missingModelHint')}</p>
                                            <Button
                                                type="button" variant="outline" size="sm"
                                                disabled={busy || paste.isFetchingAny} onClick={() => void paste.fetchMissingModels()}
                                            >
                                                {busy || paste.isFetchingAny ? <Loader2 className="size-4 animate-spin" /> : <Sparkles className="size-4" />}
                                                {tq('fetchMissing', { count: paste.summary.missingModelCount })}
                                            </Button>
                                        </div>
                                    )}
                                    {paste.summary.unknownCount > 0 && (
                                        <div className="mt-2 flex flex-wrap items-center gap-2">
                                            <p className="min-w-0 text-amber-700 dark:text-amber-300">{tq('refreshHint')}</p>
                                            <Button type="button" variant="outline" size="sm" disabled={busy} onClick={handleRefresh}>
                                                <RefreshCw className="size-4" />
                                                {tq('refreshChannels')}
                                            </Button>
                                        </div>
                                    )}
                                    {refreshError && <p className="mt-2 text-xs text-destructive">{refreshError}</p>}
                                </div>
                            )}

                            {drafts.length > 0 && (
                                <div className="space-y-2">
                                    {visibleRows.map((draft) => {
                                        const target = draft.targetChannelId === undefined ? undefined : paste.existingById[draft.targetChannelId];
                                        const live = validateDraft(draft, drafts, paste.existingChannels);
                                        const liveKeys = new Set(live.map((issue) => `${issue.field}|${issue.code}`));
                                        const issues = [...live, ...draft.issues.filter((issue) => !liveKeys.has(`${issue.field}|${issue.code}`))];
                                        return (
                                            <PastePreviewRow
                                                key={draft.id}
                                                draft={{ ...draft, issues }}
                                                runtime={paste.runtimeById[draft.id] ?? IDLE_RUNTIME}
                                                busy={busy}
                                                targetName={target?.name ?? draft.name}
                                                inheritedModels={target ? getSelectedChannelModels(target) : undefined}
                                                onPatch={(patch) => paste.updateDraft(draft.id, patch)}
                                                onRemove={() => paste.removeDraft(draft.id)}
                                                onFetchModels={() => { void paste.fetchModelsForRow(draft.id); }}
                                                onSelectAllCandidates={() => paste.selectAllDiscovered(draft.id)}
                                                onToggleCandidate={(model) => paste.toggleDiscoveredModel(draft.id, model)}
                                                onRefresh={handleRefresh}
                                            />
                                        );
                                    })}
                                    {drafts.length > PREVIEW_ROWS && (
                                        <Button
                                            type="button" variant="ghost" size="sm"
                                            onClick={() => setShowAllRows(!showAllRows)}
                                        >
                                            {showAllRows ? tq('showFewer') : tq('showRemaining', { count: drafts.length - PREVIEW_ROWS })}
                                        </Button>
                                    )}
                                </div>
                            )}

                            {drafts.length > 0 && (
                                <div className="space-y-2 border-t border-border/60 pt-3">
                                    {drafts.some((draft) => draft.targetChannelId !== undefined) && (
                                        <label className="flex items-start gap-2 text-xs text-muted-foreground">
                                            <Switch checked={paste.replaceKey} onCheckedChange={paste.setReplaceKey} />
                                            <span className="min-w-0">
                                                <span className="block">{tq('replaceKey')}</span>
                                                <span className="block text-muted-foreground/80">{tq('replaceKeyHint')}</span>
                                            </span>
                                        </label>
                                    )}
                                    <div className="flex flex-wrap items-center gap-2">
                                        <Button
                                            type="button"
                                            disabled={busy || readyCount === 0 || singleMissingModel}
                                            title={primaryHint}
                                            onClick={() => { if (singleDraft) paste.submitSingle(singleDraft.id); else paste.submitReadyBatch(); }}
                                        >
                                            {busy ? <Loader2 className="size-4 animate-spin" /> : <Upload className="size-4" />}
                                            {primaryLabel}
                                        </Button>
                                        {paste.summary.failedCount > 0 && (
                                            <Button type="button" variant="outline" disabled={busy} onClick={() => paste.retryFailed()}>
                                                <RefreshCw className="size-4" />
                                                {tq('retryFailed', { count: paste.summary.failedCount })}
                                            </Button>
                                        )}
                                        {drafts.length === 1 && onPrefillDraft && (
                                            <Button type="button" variant="ghost" disabled={busy} onClick={() => onPrefillDraft(drafts[0])}>
                                                {tq('prefillRow')}
                                            </Button>
                                        )}
                                    </div>
                                    {primaryHint && <p className="text-xs text-muted-foreground">{primaryHint}</p>}
                                </div>
                            )}
                        </div>
                    )}

                    {/* CSV panel: unchanged file upload / help / sample / results, kept mounted so picks survive tab switches */}
                    <div id="channel-import-panel-csv" role="tabpanel" aria-labelledby="channel-import-tab-csv" className={cn('mt-3', tab !== 'csv' && 'hidden')}>
                    {/* Collapsible help section */}
                    {showHelp && (
                        <div className="mt-2 rounded-xl border border-border/60 bg-muted/20 p-3 space-y-2">
                            <p className="text-xs leading-relaxed text-muted-foreground">
                                {t('formatHint')}
                            </p>
                            <div className="flex justify-end">
                                <Button
                                    type="button"
                                    variant="outline"
                                    size="sm"
                                    onClick={() => navigator.clipboard?.writeText(SAMPLE_CSV).then(() => toast.success(t('sampleCopied')))}
                                >
                                    {t('copySample')}
                                </Button>
                            </div>
                            <p className="text-xs leading-relaxed text-muted-foreground">
                                {t('afterImportHint')}
                            </p>
                        </div>
                    )}

                    {/* Always-visible operations */}
                    <div className="mt-3 grid gap-3 md:grid-cols-[minmax(0,1fr)_auto]">
                        <Input
                            ref={inputRef}
                            type="file"
                            accept=".csv,text/csv"
                            onChange={(event) => {
                                setFile(event.target.files?.[0] ?? null);
                                setResult(null);
                            }}
                        />
                        <CSVKeyImportButton file={file} replaceKey={replaceKey} disabled={importCSV.isPending}
                            label={importCSV.isPending ? t('importing') : t('start')} upload={handleImport} />
                    </div>

                    <label className="mt-3 flex items-center gap-2 text-xs text-muted-foreground">
                        <Switch checked={replaceKey} onCheckedChange={setReplaceKey} />
                        {t('replaceKey')}
                    </label>

                    {result && (
                        <div className="mt-4 rounded-xl border bg-background/60 p-3 text-xs">
                            <div className="grid grid-cols-2 gap-2 sm:grid-cols-5">
                                {[
                                    [t('total'), result.total],
                                    [t('created'), result.created],
                                    [t('updated'), result.updated],
                                    [t('skipped'), result.skipped],
                                    [t('failedCount'), result.failed],
                                ].map(([label, value]) => (
                                    <div key={label} className={cn('rounded-lg border px-3 py-2', label === t('failedCount') && result.failed > 0 ? 'border-destructive/30 text-destructive' : 'border-border')}>
                                        <div className="text-muted-foreground">{label}</div>
                                        <div className="mt-1 text-base font-semibold">{value}</div>
                                    </div>
                                ))}
                            </div>
                            {failedRows.length > 0 && (
                                <div className="mt-3 space-y-1 text-destructive">
                                    {failedRows.slice(0, 5).map((row) => (
                                        <div key={`${row.row}-${row.name}`}>{t('rowError', { row: row.row, name: row.name || t('unnamed'), error: row.error ?? '' })}</div>
                                    ))}
                                    {failedRows.length > 5 && <div>{t('moreFailed', { count: failedRows.length - 5 })}</div>}
                                </div>
                            )}
                        </div>
                    )}
                    </div>
                </div>
            </div>
        </section>
    );
}
