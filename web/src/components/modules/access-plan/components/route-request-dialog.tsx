'use client';

import { DragDropContext, Draggable, Droppable } from '@hello-pangea/dnd';
import { GripVertical, Loader2, Save } from 'lucide-react';
import type { AccessPlanRouteTarget } from '@/api/endpoints/access-plan';
import { Button } from '@/components/ui/button';
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { isSpreadMode, spreadModeValue } from '../helpers';
import type { RouteTargetsEditorProps, RouteTargetsEditorState } from '../hooks/use-route-targets-editor';
import { displayPriority, tryLevels } from '../route-mode';
import { accessPlanText } from '../text';
import { RouteModeCards, RouteTargetEditorCard, TryOrderSummary } from './route-editor-controls';

export function RouteRequestDialog({ editor, channels, channelMappings }: {
    editor: RouteTargetsEditorState;
    channels: RouteTargetsEditorProps['channels'];
    channelMappings: RouteTargetsEditorProps['channelMappings'];
}) {
    const t = accessPlanText;
    const {
        targets, setTargets, editingRequestModel, requestCloseEditor, editingSimpleMode,
        setEditingMode, editingTargets, editingMode, channelNameOf, editingRuleHead,
        setEditingRuleField, modelsForChannel, editingLines, setDraggingLine,
        onLineDragEnd, lineKey, updateTarget, moveEditorTargetToTop, setEditingPriority,
        invalid, saveBusy, draggingLine, save, closeRequestEditor, newTargetDefaults,
    } = editor;
    return (
        <Dialog open={editingRequestModel !== null} onOpenChange={(open) => { if (!open) requestCloseEditor(); }}>
            {/* 弹窗不用 translate 居中（inset-0 + m-auto，手机定高、桌面 sm:h-fit）：@hello-pangea/dnd 拖动时用 position:fixed，
                祖先有 transform 会让拖着的行偏到别处；也不用 renderClone —— 它会卸载原节点，触屏就拖不动了。 */}
            <DialogContent className="top-0 right-0 bottom-0 left-0 m-auto flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:p-0 sm:h-fit sm:max-h-[calc(100dvh-3rem)] sm:max-w-[min(72rem,calc(100vw-3rem))]">
                <DialogHeader className="shrink-0 border-b border-border px-4 py-4 pr-12 sm:px-5">
                    <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2">
                        {t('routes.quickEditTitle')}
                        {editingRequestModel ? (
                            <span className="min-w-0 break-all font-mono text-sm text-muted-foreground">
                                {cleanOneMillionModelName(editingRequestModel)}
                            </span>
                        ) : editingRequestModel !== null ? (
                            <span className="min-w-0 break-all font-mono text-sm text-muted-foreground">
                                {t('routes.unset')}
                            </span>
                        ) : null}
                    </DialogTitle>
                    <DialogDescription>{t('routes.quickEditDescription')}</DialogDescription>
                </DialogHeader>
                <div className="grid min-h-0 flex-auto gap-4 overflow-y-auto px-4 py-3 sm:px-5 lg:grid-cols-[minmax(17rem,20rem)_minmax(0,1fr)]">
                    <div className="grid min-w-0 content-start gap-3">
                        <div className="grid gap-1.5">
                            <div className="text-xs font-medium text-muted-foreground">{t('routes.modeLabel')}</div>
                            <RouteModeCards value={editingSimpleMode} onChange={setEditingMode} />
                        </div>
                        <TryOrderSummary levels={tryLevels(editingTargets, editingMode)} nameOf={channelNameOf} />
                        {editingRuleHead ? (
                            <details
                                className="rounded-2xl bg-surface-region"
                                data-slot="region"
                                open={editingRuleHead.fallback_mode === 'none' ? true : undefined}
                            >
                                <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-3 py-2 text-sm font-medium [&::-webkit-details-marker]:hidden">
                                    <span>{t('routes.advancedTitle')}</span>
                                    <span className="truncate text-xs font-normal text-muted-foreground">{t('routes.advancedHint')}</span>
                                </summary>
                                <div className="grid gap-2 border-t border-border/60 p-3">
                                    <div className="grid min-w-0 gap-1 text-xs text-muted-foreground">
                                        <span>{t('routes.fallback')}</span>
                                        <Select
                                            value={editingRuleHead.fallback_mode === 'none' ? 'none' : 'return_group'}
                                            onValueChange={(next) => setEditingRuleField({ fallback_mode: next as AccessPlanRouteTarget['fallback_mode'] })}
                                        >
                                            <SelectTrigger
                                                aria-label={t('routes.fallback')}
                                                title={t(editingRuleHead.fallback_mode === 'none' ? 'routes.fallbackNoneHint' : 'routes.fallbackReturnGroupHint')}
                                                className="w-full rounded-xl border-input bg-background text-foreground max-sm:min-h-11"
                                            >
                                                <SelectValue />
                                            </SelectTrigger>
                                            <SelectContent>
                                                <SelectItem value="return_group">{t('routes.fallbackReturnGroup')}</SelectItem>
                                                <SelectItem value="none">{t('routes.fallbackNone')}</SelectItem>
                                            </SelectContent>
                                        </Select>
                                    </div>
                                </div>
                            </details>
                        ) : null}
                    </div>
                    <div className="grid min-w-0 content-start gap-2">
                        <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                            <span className="font-medium">{t('routes.targetSummary')}</span>
                            <span className="truncate">{editingSimpleMode === 'first' ? t('routes.dragHint') : t('routes.priorityInputHint')}</span>
                        </div>
                    {editingRequestModel && (() => {
                        const currentChannelIds = new Set(editingTargets.map((t) => t.channel_id));
                        const reqKey = cleanOneMillionModelName(editingRequestModel).toLowerCase();

                        // 预先建立每个渠道在当前 request_model 下的上游模型解析
                        // 规则：
                        // 1. 优先查 channelMappings (key=request model, value=upstream model)，
                        //    若该渠道 mapping 的 fromModel 匹配 reqKey，且该渠道 selected_models 包含 mapped upstream，
                        //    则解析为 mapping value（保留清洗后的显示名）
                        // 2. 否则同名支持：若渠道 selected_models 包含与 reqKey 相同的模型名
                        // 3. 不匹配的渠道不展示
                        const availableChannelsWithUpstream = channels.flatMap((ch) => {
                            if (ch.enabled === false || currentChannelIds.has(ch.id)) return [];
                            const chModels = modelsForChannel(ch.id);

                            // 检查是否有 mapping 匹配
                            const matchedMapping = channelMappings.find(
                                (m) => m.channelId === ch.id && cleanOneMillionModelName(m.fromModel).toLowerCase() === reqKey
                            );

                            if (matchedMapping) {
                                const mappedUpstream = cleanOneMillionModelName(matchedMapping.toModel);
                                const mappedKey = mappedUpstream.toLowerCase();
                                const foundModel = chModels.find((m) => m.toLowerCase() === mappedKey);
                                if (foundModel) {
                                    return [{ channel: ch, upstreamModel: foundModel }];
                                }
                            }

                            // identity 同名匹配
                            const identityModel = chModels.find((m) => m.toLowerCase() === reqKey);
                            if (identityModel) {
                                return [{ channel: ch, upstreamModel: identityModel }];
                            }
                            return [];
                        });

                        if (availableChannelsWithUpstream.length === 0) return null;
                        // 旧版是原生下拉；换成可搜索下拉后仍保留「不选空值就不加行」的语义：
                        // 空串只用于显示占位文案，选中空串不产生任何变更。
                        const addTarget = (value: string) => {
                            const channelId = Number(value);
                            if (!channelId) return;
                            const match = availableChannelsWithUpstream.find((item) => item.channel.id === channelId);
                            if (!match) return;
                            const groupMode = editingMode;
                            const maxPriority = editingTargets.reduce((max, t) => Math.max(max, t.priority ?? 0), 0);
                            // 轮询家族新渠道进「最低层」（数字 1）：不抢现有分层；分层轮询保持 6，
                            // 否则列表里加个渠道就把这条规则悄悄降级回纯轮询。
                            const spreadRow = isSpreadMode(groupMode);
                            const rowMode = spreadRow ? spreadModeValue(groupMode) : 3;
                            // 第一行也跟规则的 fallback / 计费口径走（规则还没有目标行时从 route_profile.rules 继承），
                            // 不能把规则已有的口径改成界面默认值。
                            setTargets((current) => [
                                ...current,
                                {
                                    request_model: editingRequestModel,
                                    channel_id: channelId,
                                    upstream_model: match.upstreamModel,
                                    priority: spreadRow ? 1 : Math.max(1, maxPriority + 1),
                                    weight: 1,
                                    enabled: true,
                                    billing_model_source: newTargetDefaults.billing_model_source,
                                    billing_model_override: newTargetDefaults.billing_model_override,
                                    mode: rowMode,
                                    priority_overridden: rowMode !== 1,
                                    fallback_mode: newTargetDefaults.fallback_mode,
                                },
                            ]);
                        };
                        return (
                            <div className="flex items-center gap-2 rounded-xl border border-dashed border-border/80 bg-muted/20 p-2 text-xs">
                                <span className="shrink-0 text-muted-foreground">{t('routes.addChannel')}</span>
                                <SearchableSelect
                                    value=""
                                    onValueChange={addTarget}
                                    ariaLabel={t('routes.addChannel')}
                                    placeholder={t('routes.addChannelPlaceholder')}
                                    searchPlaceholder={t('routes.addChannelPlaceholder')}
                                    className="h-7 min-w-36 rounded-lg border-border/70 bg-background px-2 text-xs text-foreground max-sm:min-h-11"
                                    options={[
                                        { value: '', label: t('routes.addChannelPlaceholder') },
                                        ...availableChannelsWithUpstream.map(({ channel: ch }) => ({
                                            value: String(ch.id),
                                            label: `${ch.name} (#${ch.id})`,
                                            keywords: `#${ch.id}`,
                                        })),
                                    ]}
                                />
                            </div>
                        );
                    })()}
                    {editingLines.length === 0 ? (
                        <div className="rounded-xl border border-dashed border-border px-4 py-6 text-center text-sm text-muted-foreground">
                            {t('routes.empty')}
                        </div>
                    ) : (
                        <DragDropContext onBeforeCapture={() => setDraggingLine(true)} onDragEnd={onLineDragEnd}>
                            <Droppable droppableId="lines" isDropDisabled={editingSimpleMode !== 'first'}>
                                {(dropProvided) => (
                                    <div ref={dropProvided.innerRef} {...dropProvided.droppableProps} className="grid gap-2">
                                        {editingLines.map((target, lineIndex) => {
                                            const index = targets.indexOf(target);
                                            const shown = displayPriority(target, editingMode);
                                            return (
                                                <Draggable key={lineKey(target)} draggableId={lineKey(target)} index={lineIndex} isDragDisabled={editingSimpleMode !== 'first'}>
                                                    {(dragProvided, dragSnapshot) => (
                                                        <div ref={dragProvided.innerRef} {...dragProvided.draggableProps}>
                                                            <RouteTargetEditorCard
                                                                target={target}
                                                                index={index}
                                                                peerTargets={editingTargets}
                                                                channelName={channelNameOf(target.channel_id)}
                                                                updateTarget={updateTarget}
                                                                moveTargetToTop={moveEditorTargetToTop}
                                                                dragging={dragSnapshot.isDragging}
                                                                leading={editingSimpleMode === 'first' ? (
                                                                    <>
                                                                        <span
                                                                            {...dragProvided.dragHandleProps}
                                                                            aria-label={t('routes.dragHandle')}
                                                                            title={t('routes.dragHandle')}
                                                                            className="flex size-8 shrink-0 cursor-grab touch-none items-center justify-center rounded-lg text-muted-foreground hover:bg-muted active:cursor-grabbing"
                                                                        >
                                                                            <GripVertical className="size-4" />
                                                                        </span>
                                                                        <span className="shrink-0 whitespace-nowrap text-xs font-semibold text-foreground" title={t('routes.orderFillFirstHint', { order: lineIndex + 1 })}>
                                                                            {t('routes.orderLabel', { order: lineIndex + 1 })}
                                                                        </span>
                                                                    </>
                                                                ) : (
                                                                    <span className="inline-flex shrink-0 items-center gap-1" title={t('routes.priorityInputHint')}>
                                                                        <span className="whitespace-nowrap text-xs font-medium text-muted-foreground">{t('routes.priorityLabel')}</span>
                                                                        {/* ± 步进做成一个紧凑的分段控件：24px 方框 + 24px 数字格，三块贴在一起，不再散着占三格高度。 */}
                                                                        <span className="inline-flex shrink-0 items-center overflow-hidden rounded-lg border border-border/70 bg-background">
                                                                            <button
                                                                                type="button"
                                                                                data-compact="true"
                                                                                className="flex size-6 items-center justify-center text-sm leading-none text-foreground hover:bg-muted disabled:opacity-40"
                                                                                disabled={shown <= 1}
                                                                                aria-label={t('routes.tierDown')}
                                                                                title={t('routes.tierDown')}
                                                                                onClick={() => setEditingPriority(target, shown - 1)}
                                                                            >−</button>
                                                                            <Input
                                                                                type="number"
                                                                                inputMode="numeric"
                                                                                min={1}
                                                                                value={shown}
                                                                                aria-label={t('routes.priorityLabel')}
                                                                                onChange={(event) => setEditingPriority(target, Number(event.target.value))}
                                                                                className="h-6 w-9 min-w-0 rounded-none border-0 px-0 text-center text-xs font-semibold tabular-nums shadow-none focus-visible:ring-0 [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                                                                            />
                                                                            <button
                                                                                type="button"
                                                                                data-compact="true"
                                                                                className="flex size-6 items-center justify-center text-sm leading-none text-foreground hover:bg-muted"
                                                                                aria-label={t('routes.tierUp')}
                                                                                title={t('routes.tierUp')}
                                                                                onClick={() => setEditingPriority(target, shown + 1)}
                                                                            >+</button>
                                                                        </span>
                                                                    </span>
                                                                )}
                                                            />
                                                        </div>
                                                    )}
                                                </Draggable>
                                            );
                                        })}
                                        {dropProvided.placeholder}
                                    </div>
                                )}
                            </Droppable>
                        </DragDropContext>
                    )}
                    </div>
                </div>
                <DialogFooter className="shrink-0 flex-col gap-2 border-t border-border px-4 py-3 sm:flex-row sm:px-5">
                    <DialogClose asChild>
                        <Button type="button" variant="outline" className="rounded-xl">
                            <span className="min-w-0 truncate">{t('routes.close')}</span>
                        </Button>
                    </DialogClose>
                    <Button
                        type="button"
                        className="rounded-xl"
                        disabled={invalid || saveBusy || draggingLine}
                        onClick={() => save(closeRequestEditor)}
                    >
                        {saveBusy ? <Loader2 className="size-4 animate-spin" /> : <Save className="size-4" />}
                        <span className="min-w-0 truncate">{t('actions.save')}</span>
                    </Button>
                </DialogFooter>
            </DialogContent>
        </Dialog>
    );
}
