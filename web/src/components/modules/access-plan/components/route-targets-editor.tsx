'use client';

import { useRouteTargetsEditor, type RouteTargetsEditorProps } from '../hooks/use-route-targets-editor';
import { RouteFlowCanvas } from './route-flow-canvas';
import { RouteJsonEditor } from './route-json-editor';
import { RouteRequestDialog } from './route-request-dialog';
import { UnsavedChangesConfirm } from './unsaved-changes-confirm';

export function RouteTargetsEditor(props: RouteTargetsEditorProps) {
    const { plan, channels, channelMappings, modelNames, channelModels, channelModelsReady } = props;
    const editor = useRouteTargetsEditor(props);
    const {
        staleTargetCount, invalid, saveBusy, save, canvasRows,
        openRequestEditor, changeCanvasPriority, setPriorityHover, openJson,
        confirmCloseOpen, setConfirmCloseOpen, discardRequestEditor, requestModelListId,
    } = editor;
    return (
        // 手机：页面级容器自己滚时已带 --mobile-nav-height 安全底距，这里不再叠 pb-24；
        // sm+ 本容器才是真正的滚动容器，安全底距落到这里一次（<md 走 --mobile-nav-height，md+ 收回 1rem）。
        <div className="flex flex-none flex-col gap-2 pr-1 sm:min-h-0 sm:flex-1 sm:overflow-y-auto sm:pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
            {/* 画布自带唯一一条顶栏（视图 / 筛选 / 搜索 / JSON / 待配渠道 / 保存）。
                原来这里还有一条重复的工具条（标题 + 线路数 + 失效数 + 保存）：整条删掉，
                桌面因此省下一次约 52px 的工具条和 12px 间距（约 64px 设计空间，实际距离留云端验收）。
                保存口径原样搬过去：disabled = invalid || saveBusy，spinner 跟 saveBusy，失效数照旧可见。 */}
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
                onSave={() => save()}
                saveDisabled={invalid || saveBusy}
                saveBusy={saveBusy}
                draft={editor.localDirty}
                saveFailed={editor.saveFailed}
                configError={props.configError}
                staleTargetCount={staleTargetCount}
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
