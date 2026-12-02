'use client';

import { GitBranch, Loader2, Save } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useRouteTargetsEditor, type RouteTargetsEditorProps } from '../hooks/use-route-targets-editor';
import { accessPlanText } from '../text';
import { RouteFlowCanvas } from './route-flow-canvas';
import { RouteJsonEditor } from './route-json-editor';
import { RouteRequestDialog } from './route-request-dialog';
import { UnsavedChangesConfirm } from './unsaved-changes-confirm';

export function RouteTargetsEditor(props: RouteTargetsEditorProps) {
    const { plan, channels, channelMappings, modelNames, channelModels, channelModelsReady } = props;
    const editor = useRouteTargetsEditor(props);
    const t = accessPlanText;
    const {
        editableTargets, staleTargetCount, invalid, saveBusy, save, canvasRows,
        openRequestEditor, changeCanvasPriority, setPriorityHover, openJson,
        confirmCloseOpen, setConfirmCloseOpen, discardRequestEditor, requestModelListId,
    } = editor;
    return (
        <div className="flex flex-none flex-col gap-3 pr-1 pb-24 sm:min-h-0 sm:flex-1 sm:overflow-y-auto md:pb-4">
            <div className="flex shrink-0 flex-col gap-2 rounded-2xl border border-border/70 bg-card/70 p-2 sm:flex-row sm:items-center sm:justify-between">
                <div className="hidden min-w-0 items-center gap-2 px-1 text-xs text-muted-foreground sm:flex">
                    <GitBranch className="size-4 shrink-0 text-primary" />
                    <span className="min-w-0 truncate">{t('routes.canvasTitle')}</span>
                    <Badge variant="outline" className="rounded-full">{t('routes.targetCount', { count: editableTargets.length })}</Badge>
                    {staleTargetCount > 0 ? (
                        <Badge variant="secondary" className="rounded-full text-amber-600 dark:text-amber-300">
                            {t('routes.hiddenStale', { count: staleTargetCount })}
                        </Badge>
                    ) : null}
                </div>
                <div className="flex min-w-0 flex-wrap items-center gap-2 sm:justify-end">
                    <Button
                        type="button"
                        className="rounded-xl"
                        disabled={invalid || saveBusy}
                        onClick={() => save()}
                    >
                        {saveBusy ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        <span className="min-w-0 truncate">{t('actions.save')}</span>
                    </Button>
                </div>
            </div>

            <RouteFlowCanvas
                plan={plan}
                rows={canvasRows}
                channels={channels}
                channelMappings={channelMappings}
                modelNames={modelNames}
                channelModels={channelModels}
                channelModelsReady={channelModelsReady}
                onEditRequest={openRequestEditor}
                onPriorityChange={changeCanvasPriority}
                onPriorityHover={setPriorityHover}
                onOpenJson={openJson}
            />

            <RouteJsonEditor editor={editor} />
            <RouteRequestDialog editor={editor} channels={channels} channelMappings={channelMappings} />

            <UnsavedChangesConfirm
                open={confirmCloseOpen}
                onKeepEditing={() => setConfirmCloseOpen(false)}
                onDiscard={discardRequestEditor}
            />

            <datalist id={requestModelListId}>
                {modelNames.map((model) => <option key={model} value={model} />)}
            </datalist>
        </div>
    );
}
