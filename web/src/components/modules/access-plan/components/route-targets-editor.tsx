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
        // 手机：页面级容器自己滚时已带 --mobile-nav-height 安全底距，这里不再叠 pb-24；
        // sm+ 本容器才是真正的滚动容器，安全底距落到这里一次（<md 走 --mobile-nav-height，md+ 收回 1rem）。
        <div className="flex flex-none flex-col gap-3 pr-1 sm:min-h-0 sm:flex-1 sm:overflow-y-auto sm:pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
            <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-2xl border border-border/70 bg-card/70 p-2">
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
                <div className="ml-auto flex min-w-0 items-center gap-2">
                    <Badge variant="outline" className="rounded-full sm:hidden">
                        {t('routes.targetCount', { count: editableTargets.length })}
                    </Badge>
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

            <RouteJsonEditor editor={editor} plan={plan} channels={channels} channelModels={channelModels} channelMappings={channelMappings} channelModelsReady={channelModelsReady} />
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
