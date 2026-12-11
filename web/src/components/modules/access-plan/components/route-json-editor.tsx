'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import type { RouteTargetsEditorProps, RouteTargetsEditorState } from '../hooks/use-route-targets-editor';
import { buildRouteDirectory, mergeRouteCandidates, routeReplacementSummary, serializeRouteTargets, validateRouteJSON } from '../json-editor-helpers';
import { accessPlanText } from '../text';
import { RouteJsonDirectory } from './route-json-directory';

export function RouteJsonEditor({ editor, plan, channels, channelModels, channelMappings, channelModelsReady }: {
    editor: RouteTargetsEditorState;
} & Pick<RouteTargetsEditorProps, 'plan' | 'channels' | 'channelModels' | 'channelMappings' | 'channelModelsReady'>) {
    const t = accessPlanText;
    const { advancedRef, applyJSON, fillJSON, ensureJSON, jsonText, setJsonText, jsonDirty, targets } = editor;
    const [preview, setPreview] = useState(false);
    const [resetOpen, setResetOpen] = useState(false);
    // 复制后就地回一句「JSON 已复制」（1600ms 后复位），不靠 toast 跳宽度。
    const [copied, setCopied] = useState(false);
    const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
    useEffect(() => () => { if (timer.current) clearTimeout(timer.current); }, []);
    const flash = () => { setCopied(true); if (timer.current) clearTimeout(timer.current); timer.current = setTimeout(() => setCopied(false), 1600); };
    const directory = useMemo(() => buildRouteDirectory(channels, channelModels, channelMappings), [channels, channelModels, channelMappings]);
    const validation = useMemo(() => validateRouteJSON(jsonText, channels, directory, channelModelsReady), [jsonText, channels, directory, channelModelsReady]);
    const summary = useMemo(() => routeReplacementSummary(targets, validation.targets), [targets, validation.targets]);
    const changeText = (value: string) => { setJsonText(value); setPreview(false); };
    const reset = () => { fillJSON(); setPreview(false); setResetOpen(false); };
    const exportJSON = () => {
        if (validation.errors.length > 0) {
            setPreview(true);
            toast.error(t('toast.jsonInvalid'));
            return null;
        }
        return serializeRouteTargets(validation.targets);
    };
    const copyJSON = async () => {
        const content = exportJSON();
        if (content === null) return;
        try {
            await navigator.clipboard.writeText(content);
            flash();
            toast.success(t('routes.jsonCopied'));
        } catch {
            toast.error(t('routes.jsonCopyFailed'));
        }
    };
    const downloadJSON = () => {
        const content = exportJSON();
        if (content === null) return;
        const slug = plan.slug.replace(/[^a-zA-Z0-9_-]/g, '-') || String(plan.id);
        const url = URL.createObjectURL(new Blob([content], { type: 'application/json;charset=utf-8' }));
        const anchor = document.createElement('a');
        anchor.href = url;
        anchor.download = `plan-${slug}-routes.json`;
        document.body.appendChild(anchor);
        anchor.click();
        anchor.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
    };
    const mergeCandidates: Parameters<typeof RouteJsonDirectory>[0]['onMerge'] = (selected) => {
        if (validation.errors.length > 0) {
            setPreview(true);
            toast.error(t('routes.jsonMergeInvalid'));
            return false;
        }
        changeText(serializeRouteTargets(mergeRouteCandidates(validation.targets, selected)));
        toast.success(t('routes.jsonMerged'));
        return true;
    };

    return (
        <details
            ref={advancedRef}
            onToggle={(event) => { if (event.currentTarget.open) ensureJSON(); }}
            className="shrink-0 rounded-2xl border border-border/70 bg-card/70"
        >
            <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-4 py-2 text-sm font-medium text-foreground">
                <span className="min-w-0 truncate">{t('routes.batchTitle')}</span>
                <span className="min-w-0 truncate text-xs font-normal text-muted-foreground">{t('routes.batchHint')}</span>
            </summary>
            <div className="grid min-w-0 gap-4 border-t border-border/70 p-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
                <div className="grid min-w-0 content-start gap-4">
                    <div className="flex flex-wrap items-center gap-2">
                        <h3 className="text-sm font-medium">{t('routes.jsonTitle')}</h3>
                        <Tooltip side="top">
                            <TooltipTrigger asChild>
                                <button type="button" aria-label={t('routes.jsonHelpLabel')} className="inline-flex size-8 items-center justify-center rounded-full text-xs text-muted-foreground hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">?</button>
                            </TooltipTrigger>
                            <TooltipContent className="max-w-xs break-words">{t('routes.jsonHelp')}</TooltipContent>
                        </Tooltip>
                    </div>
                    <div className="flex min-w-0 flex-wrap gap-2">
                        <Button type="button" variant="outline" size="sm" onClick={() => void copyJSON()}>
                            <span data-slot="state-stack"><span key={copied ? 'c' : 'i'} data-state-label="">{copied ? t('routes.jsonCopied') : t('routes.jsonCopy')}</span><span aria-hidden="true" data-ghost={t('routes.jsonCopy')} /><span aria-hidden="true" data-ghost={t('routes.jsonCopied')} /></span>
                        </Button>
                        <Button type="button" variant="outline" size="sm" onClick={downloadJSON}>{t('routes.jsonDownload')}</Button>
                        <Button type="button" variant="ghost" size="sm" onClick={() => { if (jsonDirty) setResetOpen(true); else reset(); }}>{t('routes.jsonRefill')}</Button>
                    </div>
                    {targets.length === 0 && <p className="text-xs text-muted-foreground">{t('routes.jsonEmpty')}</p>}
                    <textarea
                        value={jsonText}
                        onChange={(event) => changeText(event.target.value)}
                        aria-label={t('routes.jsonTitle')}
                        spellCheck={false}
                        className="min-h-80 w-full min-w-0 rounded-xl border border-input bg-background px-4 py-2 font-mono text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    />
                    <Button type="button" variant="outline" className="justify-self-start" onClick={() => setPreview(true)} disabled={jsonText.trim().length === 0}>{t('routes.jsonPreview')}</Button>
                    {preview && (
                        <section aria-live="polite" className="grid min-w-0 gap-2 rounded-xl border border-border/70 bg-muted/15 p-4">
                            {validation.errors.length > 0 ? (
                                <ul role="alert" className="grid gap-1 text-xs text-destructive">
                                    {validation.errors.map((error, index) => <li key={index} className="break-words">{error}</li>)}
                                </ul>
                            ) : (
                                <>
                                    <p className="break-words text-sm font-medium">{t('routes.jsonSummary', { added: summary.added, modified: summary.modified, removed: summary.removed })}</p>
                                    {summary.clearsAll && <p className="text-xs font-medium text-destructive">{t('routes.jsonClearWarning')}</p>}
                                    <p className="text-xs text-muted-foreground">{t('routes.jsonDraftHint')}</p>
                                    <Button type="button" variant={summary.clearsAll ? 'destructive' : 'default'} className="justify-self-start" onClick={() => { applyJSON(validation.targets); setPreview(false); }}>{t('routes.jsonApply')}</Button>
                                </>
                            )}
                            {validation.warnings.length > 0 && (
                                <ul className="grid gap-1 text-xs text-amber-700 dark:text-amber-300">
                                    {validation.warnings.map((warning, index) => <li key={index} className="break-words">{warning}</li>)}
                                </ul>
                            )}
                        </section>
                    )}
                </div>
                <RouteJsonDirectory directory={directory} targets={validation.errors.length === 0 ? validation.targets : targets} modelsReady={channelModelsReady} onMerge={mergeCandidates} />
            </div>
            <Dialog open={resetOpen} onOpenChange={setResetOpen}>
                <DialogContent className="w-[calc(100vw-2rem)] max-w-sm rounded-2xl sm:max-w-sm">
                    <DialogHeader>
                        <DialogTitle>{t('routes.jsonResetTitle')}</DialogTitle>
                        <DialogDescription>{t('routes.jsonResetHint')}</DialogDescription>
                    </DialogHeader>
                    <DialogFooter className="flex-row justify-end gap-2">
                        <Button type="button" variant="outline" onClick={() => setResetOpen(false)} autoFocus>{t('actions.cancel')}</Button>
                        <Button type="button" variant="destructive" onClick={reset}>{t('routes.jsonRefill')}</Button>
                    </DialogFooter>
                </DialogContent>
            </Dialog>
        </details>
    );
}
