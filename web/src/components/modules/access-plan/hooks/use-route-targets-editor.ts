'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { DropResult } from '@hello-pangea/dnd';
import { type AccessPlan, type AccessPlanRouteTarget, useUpdateAccessPlanRouteTargets } from '@/api/endpoints/access-plan';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { routeTargetsServerVersion, shouldResyncRouteTargets } from '../canvas-viewport';
import { applyFrozenOrder, captureOrder, createLatestSaveQueue, decideDialogClose, FROZEN_ORDER_IDLE_MS, sameDraft, shouldReleaseFrozenOrder, type FrozenOrder, type SaveOutcome } from '../edit-state';
import { activeRouteTargets, apiErrorMessage, buildChannelModelIndex, clampRoutePriority, cleanRouteTargetModels, groupedRouteTargets, isSpreadMode, mapRule, moveRouteTargetToTop, normalizeRouteMode, SPREAD_TIERED_MODE, spreadModeValue, withoutPromptFields } from '../helpers';
import { displayPriority, moveItem, renumberFirst, setRotatePriority, simpleModeOf, sortByTryOrder, switchToFirst, switchToRotate, type SimpleRouteMode } from '../route-mode';
import { accessPlanText } from '../text';
import type { AccessPlanRouteSaveResult, ChannelModelMapping, RouteChannelModel, RouteSaveJob } from '../types';

export type RouteTargetsEditorProps = {
    plan: AccessPlan;
    channels: Array<{ id: number; name: string; enabled: boolean }>;
    channelMappings: ChannelModelMapping[];
    modelNames: string[];
    channelModels: RouteChannelModel[];
    channelModelsReady: boolean;
};

export function useRouteTargetsEditor({ plan, channels, channelModels, channelModelsReady }: RouteTargetsEditorProps) {
    const t = accessPlanText;
    const updateRoutes = useUpdateAccessPlanRouteTargets();
    const [targets, setTargets] = useState<AccessPlanRouteTarget[]>(() => plan.route_targets.map(cleanRouteTargetModels));
    // baseline = 最近一次和服务器对齐的 targets（列表回刷或保存回包）。本地和它不一样 = 有没保存的改动。
    const [baseline, setBaseline] = useState<AccessPlanRouteTarget[]>(() => plan.route_targets.map(cleanRouteTargetModels));
    // 保存排队里还有活（在飞或排着）。比 updateRoutes.isPending 准：那个只看最后一次 mutate。
    const [saveBusy, setSaveBusy] = useState(false);
    const localDirty = useMemo(() => !sameDraft(targets, baseline), [targets, baseline]);
    // 服务器数据变了就以服务器为准重置本地 targets（见 routeTargetsServerVersion 的说明：
    // 父级 key 里的 updated_at 后端从不返回，原来那套刷新从未生效）。原地同步，画布节点按同 id 更新、视口不动。
    // 保存在路上或本地有没保存的改动时不重置，免得列表回刷把正在改的东西冲掉。
    const serverVersion = useMemo(() => routeTargetsServerVersion(plan), [plan]);
    const [syncedServerVersion, setSyncedServerVersion] = useState(serverVersion);
    if (shouldResyncRouteTargets(syncedServerVersion, serverVersion, saveBusy, localDirty)) {
        const fresh = plan.route_targets.map(cleanRouteTargetModels);
        setSyncedServerVersion(serverVersion);
        setTargets(fresh);
        setBaseline(fresh);
    }
    const [jsonText, setJsonText] = useState('');
    const [editingRequestModel, setEditingRequestModel] = useState<string | null>(null);
    // 弹窗打开那一刻的 targets：关窗时拿它判断改没改，选「不保存」时退回它。
    const [dialogSnapshot, setDialogSnapshot] = useState<AccessPlanRouteTarget[] | null>(null);
    const [confirmCloseOpen, setConfirmCloseOpen] = useState(false);
    // 轮询里改数字时行不跟着跳：第一次改数字时记下顺序，之后按它排（新加的放最后）；重新打开 / 切换方式时清掉。
    const [dialogOrder, setDialogOrder] = useState<string[] | null>(null);
    const [draggingLine, setDraggingLine] = useState(false);
    const requestModelListId = `access-plan-request-models-${plan.id}`;
    const channelModelIndex = useMemo(
        () => buildChannelModelIndex(channelModels, channelModelsReady),
        [channelModels, channelModelsReady]
    );
    const editableTargets = useMemo(() => activeRouteTargets(targets, channelModelIndex), [targets, channelModelIndex]);
    // 画布展示全部映射（含已失效的），失效项在渲染层打「已失效」标，不再静默隐藏。
    const sortedCanvasRows = useMemo(() => groupedRouteTargets(targets), [targets]);
    // 点 +/− 期间卡片先不换位（见 edit-state.ts）：松手、停手一会儿、保存落定后再按新数字重排。
    const [frozenOrder, setFrozenOrder] = useState<FrozenOrder | null>(null);
    const [lastPriorityChangeAt, setLastPriorityChangeAt] = useState(0);
    const [priorityHover, setPriorityHover] = useState(false);
    const canvasRows = useMemo(() => applyFrozenOrder(sortedCanvasRows, frozenOrder), [sortedCanvasRows, frozenOrder]);
    const canvasRowsRef = useRef(canvasRows);
    canvasRowsRef.current = canvasRows;
    useEffect(() => {
        if (!frozenOrder || saveBusy || priorityHover) return;
        const wait = Math.max(0, FROZEN_ORDER_IDLE_MS - (Date.now() - lastPriorityChangeAt));
        const timer = setTimeout(() => {
            if (shouldReleaseFrozenOrder({ now: Date.now(), lastChangeAt: lastPriorityChangeAt, saving: false, hovering: false })) {
                setFrozenOrder(null);
            }
        }, wait + 16);
        return () => clearTimeout(timer);
    }, [frozenOrder, saveBusy, priorityHover, lastPriorityChangeAt]);
    const staleTargetCount = targets.length - editableTargets.length;
    const editingRequestKey = editingRequestModel ? cleanOneMillionModelName(editingRequestModel).toLowerCase() : '';
    const editingTargets = useMemo(() => (
        editingRequestModel !== null
            ? editableTargets.filter((target) => cleanOneMillionModelName(target.request_model).toLowerCase() === editingRequestKey)
            : []
    ), [editableTargets, editingRequestKey, editingRequestModel]);

    const modelsForChannel = (channelId: number) => (
        channelModels
            .filter((model) => model.channel_id === channelId && model.enabled !== false)
            .map((model) => cleanOneMillionModelName(model.name))
            .filter(Boolean)
            .sort((a, b) => a.localeCompare(b))
    );

    const openRequestEditor = useCallback((requestModel: string) => {
        setDialogSnapshot(targetsRef.current);
        setDialogOrder(null);
        setEditingRequestModel(requestModel);
    }, []);

    const updateTarget = (index: number, patch: Partial<AccessPlanRouteTarget>) => {
        setTargets((current) => {
            const next = current.map((target, currentIndex) => (
                currentIndex === index ? { ...target, ...patch } : target
            ));
            // mode 挂在规则（request_model 级）上：改了某条 target 的分流模式，
            // 同一请求模型的其他 target 一起同步，避免保存时规则内 mode 打架。
            if (patch.mode !== undefined) {
                const requestKey = cleanOneMillionModelName(next[index]?.request_model ?? '').toLowerCase();
                if (requestKey) {
                    return next.map((target) => (
                        cleanOneMillionModelName(target.request_model).toLowerCase() === requestKey
                            ? { ...target, mode: patch.mode }
                            : target
                    ));
                }
            }
            return next;
        });
    };

    // save() submits the full `targets` array, so validation must cover the same
    // set -- editableTargets already filters out stale targets, which would let a
    // stale target with malformed fields (channel_id<=0 / empty request_model) slip
    // past the frontend gate and fail with a backend 400.
    const invalid = targets.some((target) => (
        target.request_model.trim().length === 0 ||
        target.channel_id <= 0 ||
        target.upstream_model.trim().length === 0 ||
        (
            target.billing_model_source === 'override_model' &&
            (target.billing_model_override?.trim().length ?? 0) === 0
        )
    ));

    const saveTargets = (
        nextTargets: AccessPlanRouteTarget[],
        successMessage = t('toast.routesUpdated'),
        onSuccess?: () => void,
        restoreOnError = false,
    ) => {
        // 按 request_model 分组归一化：
        // 1. 同一 request_model 下 targets 统一 mode（以组内首个明确设置的 mode 为准，默认 fill_first 即 mode=3）
        // 2. 纯轮询 (mode=1)：全部 priority=1, priority_overridden=false（选路本来就不看数字）
        // 3. 分层轮询 (mode=6)：保留每个 target 的数字（≥1）并标 priority_overridden=true，
        //    数字越大越先尝试；保存时绝不清零，否则画布上的 +/− 就成了假按钮。
        // 4. fill_first (mode=3 优先填充)：这是人工排序保存，必须同 rule 所有 target 无条件 priority_overridden=true，按分配的 priority (1..N) 保存
        const groups = new Map<string, AccessPlanRouteTarget[]>();
        nextTargets.forEach((target) => {
            const key = cleanOneMillionModelName(target.request_model).toLowerCase();
            const group = groups.get(key) ?? [];
            group.push(target);
            groups.set(key, group);
        });

        const normalizedTargets: AccessPlanRouteTarget[] = [];
        groups.forEach((groupTargets) => {
            const rowMode = normalizeRouteMode(groupTargets.find((t) => t.mode !== undefined)?.mode);
            if (rowMode === 1 || rowMode === SPREAD_TIERED_MODE) {
                const tiered = rowMode === SPREAD_TIERED_MODE;
                groupTargets.forEach((target) => {
                    normalizedTargets.push({
                        ...target,
                        mode: rowMode,
                        priority: tiered ? clampRoutePriority(target.priority) : 1,
                        priority_overridden: tiered,
                    });
                });
            } else {
                // 优先填充：人工排序保存，无条件 priority_overridden=true
                groupTargets.forEach((target, i) => {
                    const assignedPriority = Number.isFinite(target.priority)
                        ? clampRoutePriority(target.priority)
                        : clampRoutePriority(i + 1);
                    normalizedTargets.push({
                        ...target,
                        mode: 3,
                        priority: assignedPriority,
                        priority_overridden: true,
                    });
                });
            }
        });

        saveQueue.submit({
            sourceTargets: nextTargets,
            successMessage,
            onSuccess,
            restoreOnError,
            payload: {
                access_plan_id: plan.id,
                targets: normalizedTargets.map((target, index) => ({
                    ...withoutPromptFields(target),
                    request_model: cleanOneMillionModelName(target.request_model),
                    upstream_model: cleanOneMillionModelName(target.upstream_model),
                    priority: Number.isFinite(target.priority) ? clampRoutePriority(target.priority) : clampRoutePriority(index + 1),
                    weight: 1,
                    enabled: target.enabled,
                    billing_model_source: target.billing_model_source ?? 'request_model',
                    billing_model_override: cleanOneMillionModelName(target.billing_model_override ?? '') || undefined,
                    mode: isSpreadMode(target.mode) ? spreadModeValue(target.mode) : 3,
                    priority_overridden: target.priority_overridden,
                    fallback_mode: target.fallback_mode ?? 'return_group',
                })),
            },
        });
    };

    // 保存排队：同一时间只发一个，排着的只留最新整表；只有最后一次的结果覆盖本地（见 edit-state.ts）。
    const mutateRoutesRef = useRef(updateRoutes.mutateAsync);
    mutateRoutesRef.current = updateRoutes.mutateAsync;
    const settleSaveRef = useRef<(outcome: SaveOutcome<RouteSaveJob, AccessPlanRouteSaveResult>) => void>(() => {});
    const [saveQueue] = useState(() => createLatestSaveQueue<RouteSaveJob, AccessPlanRouteSaveResult>(
        (job) => mutateRoutesRef.current(job.payload),
        (outcome) => settleSaveRef.current(outcome),
        setSaveBusy,
    ));
    settleSaveRef.current = (outcome) => {
        // 后面还有更新的整表在排队：这次的结果不覆盖本地，也不提示，等最后一次。
        if (outcome.superseded) return;
        const job = outcome.payload;
        // 发出去之后本地又改了（比如保存在路上时打开弹窗改了东西）：只更新 baseline，不冲掉本地。
        const untouchedSince = sameDraft(targetsRef.current, job.sourceTargets);
        if (outcome.ok) {
            const fresh = (outcome.value.route_targets ?? []).map(cleanRouteTargetModels);
            setBaseline(fresh);
            setSyncedServerVersion(routeTargetsServerVersion({ id: plan.id, route_targets: outcome.value.route_targets ?? [] }));
            if (untouchedSince) {
                setTargets(fresh);
                setDialogSnapshot((snapshot) => (snapshot ? fresh : snapshot));
            }
            toast.success(job.successMessage);
            job.onSuccess?.();
            return;
        }
        if (job.restoreOnError && untouchedSince) setTargets(baselineRef.current);
        toast.error(t('toast.routesUpdateFailed'), { description: apiErrorMessage(outcome.error) });
    };
    const baselineRef = useRef(baseline);
    baselineRef.current = baseline;

    const saveTargetsRef = useRef(saveTargets);
    saveTargetsRef.current = saveTargets;
    const channelModelIndexRef = useRef(channelModelIndex);
    channelModelIndexRef.current = channelModelIndex;
    const targetsRef = useRef(targets);
    targetsRef.current = targets;

    // 画布节点上的 +/−：
    // - 轮询：改这个渠道的优先级数字；整条规则升级成 mode 6（数字真正起作用，见 route-mode.ts）。
    // - 优先：和上一个 / 下一个换位置，重编 1..N（原版是 ±1 改顺位值，会和邻居撞成同一个数字，
    //   撞了以后按渠道 ID 定先后，点了 ＋ 经常看不出变化）。
    const changeCanvasPriority = useCallback((targetId: number, nextPriorityRaw: number) => {
        const current = targetsRef.current;
        const index = current.findIndex((target) => target.id === targetId);
        if (index < 0) return;
        const selected = current[index];
        const next = mapRule(current, selected.request_model, (group) => {
            const mode = normalizeRouteMode(group.find((target) => target.mode !== undefined)?.mode);
            const own = group.indexOf(selected);
            if (simpleModeOf(mode) === 'rotate') {
                const nextPriority = clampRoutePriority(nextPriorityRaw);
                if (displayPriority(selected, mode) === nextPriority) return group;
                return setRotatePriority(group, own, nextPriority);
            }
            const ordered = sortByTryOrder(group, mode);
            const at = ordered.indexOf(selected);
            const delta = nextPriorityRaw < clampRoutePriority(selected.priority) ? -1 : 1;
            const to = at + delta;
            if (to < 0 || to >= ordered.length) return group;
            return renumberFirst(moveItem(ordered, at, to));
        });
        if (next === current || sameDraft(next, current)) return;
        setFrozenOrder((frozen) => frozen ?? captureOrder(canvasRowsRef.current));
        setLastPriorityChangeAt(Date.now());
        setTargets(next);
        saveTargetsRef.current(
            next,
            t('toast.routesUpdated'),
            undefined,
            true,
        );
    }, [t]);

    const moveEditorTargetToTop = useCallback((targetIndex: number) => {
        const current = targetsRef.current;
        const next = moveRouteTargetToTop(current, targetIndex);
        setTargets(next);
        saveTargetsRef.current(next, t('toast.routesUpdated'), undefined, true);
    }, [t]);

    const save = (onSuccess?: () => void) => saveTargets(targets, t('toast.routesUpdated'), onSuccess);

    const closeRequestEditor = () => {
        setConfirmCloseOpen(false);
        setEditingRequestModel(null);
        setDialogSnapshot(null);
        setDialogOrder(null);
        setDraggingLine(false);
    };

    // ── 编辑弹窗：分配方式 / 顺序 / 数字 —— 都是规则级的，改的是整条规则 ──
    const editingMode = normalizeRouteMode(editingTargets.find((target) => target.mode !== undefined)?.mode);
    const editingSimpleMode = simpleModeOf(editingMode);
    const lineKey = (target: AccessPlanRouteTarget) => (target.id !== undefined ? `id:${target.id}` : `ch:${target.channel_id}:${target.upstream_model}`);
    const editingLines = (() => {
        const ordered = sortByTryOrder(editingTargets, editingMode);
        if (editingSimpleMode === 'first' || !dialogOrder) return ordered;
        const rank = new Map(dialogOrder.map((key, index) => [key, index]));
        return [...ordered].sort((a, b) => (rank.get(lineKey(a)) ?? Infinity) - (rank.get(lineKey(b)) ?? Infinity));
    })();
    const editingLinesRef = useRef(editingLines);
    editingLinesRef.current = editingLines;
    const updateEditingRule = (fn: (group: AccessPlanRouteTarget[]) => AccessPlanRouteTarget[]) => {
        if (editingRequestModel === null) return;
        setTargets((current) => mapRule(current, editingRequestModel, fn));
    };
    const setEditingMode = (next: SimpleRouteMode) => {
        if (next === editingSimpleMode) return;
        setDialogOrder(null);
        updateEditingRule((group) => (next === 'first' ? switchToFirst(group) : switchToRotate(group)));
    };
    const setEditingPriority = (target: AccessPlanRouteTarget, priority: number) => {
        if (editingSimpleMode !== 'rotate') return;
        setDialogOrder((order) => order ?? editingLinesRef.current.map(lineKey));
        updateEditingRule((group) => {
            const own = group.findIndex((item) => lineKey(item) === lineKey(target));
            return own < 0 ? group : setRotatePriority(group, own, priority);
        });
    };
    const onLineDragEnd = (result: DropResult) => {
        setDraggingLine(false);
        if (!result.destination || result.destination.index === result.source.index) return;
        const orderedKeys = editingLinesRef.current.map(lineKey);
        const movedKeys = moveItem(orderedKeys, result.source.index, result.destination.index);
        updateEditingRule((group) => {
            const byKey = new Map(group.map((target) => [lineKey(target), target]));
            const ordered = movedKeys.map((key) => byKey.get(key)).filter((target): target is AccessPlanRouteTarget => Boolean(target));
            const renumbered = renumberFirst(ordered);
            const next = new Map(renumbered.map((target) => [lineKey(target), target]));
            return group.map((target) => next.get(lineKey(target)) ?? target);
        });
    };
    const editingRuleHead = editingTargets[0];
    const setEditingRuleField = (patch: Partial<AccessPlanRouteTarget>) => updateEditingRule((group) => group.map((target) => ({ ...target, ...patch })));
    const channelNameOf = (channelId: number) => channels.find((channel) => channel.id === channelId)?.name ?? t('routes.missingChannel', { id: channelId });

    const dialogDirty = editingRequestModel !== null && dialogSnapshot !== null && !sameDraft(targets, dialogSnapshot);
    const requestCloseEditor = () => {
        if (decideDialogClose(dialogDirty) === 'confirm') {
            setConfirmCloseOpen(true);
            return;
        }
        closeRequestEditor();
    };
    const discardRequestEditor = () => {
        if (dialogSnapshot) setTargets(dialogSnapshot);
        closeRequestEditor();
    };

    // 分流模式只在「高级编辑」的分流模式下拉里改（updateTarget 会把同一条 request_model 的
    // 所有 target 一起同步，因为 mode 是规则级字段）。旧的画布行内下拉是死代码，已删除。
    const fillJSON = () => {
        setJsonText(JSON.stringify(targets.map((target) => ({
            request_model: cleanOneMillionModelName(target.request_model),
            channel_id: target.channel_id,
            upstream_model: cleanOneMillionModelName(target.upstream_model),
            priority: clampRoutePriority(target.priority ?? 1),
            weight: 1,
            enabled: target.enabled,
            billing_model_source: target.billing_model_source ?? 'request_model',
            billing_model_override: cleanOneMillionModelName(target.billing_model_override ?? ''),
            mode: isSpreadMode(target.mode) ? spreadModeValue(target.mode) : 3,
            fallback_mode: target.fallback_mode ?? 'return_group',
        })), null, 2));
    };

    const advancedRef = useRef<HTMLDetailsElement>(null);
    const openJson = () => {
        fillJSON();
        const node = advancedRef.current;
        if (node) {
            node.open = true;
            node.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        }
    };

    const applyJSON = () => {
        try {
            const parsed = JSON.parse(jsonText) as Array<Partial<AccessPlanRouteTarget>> | { targets?: Array<Partial<AccessPlanRouteTarget>> };
            const rawTargets = Array.isArray(parsed) ? parsed : parsed.targets;
            if (!Array.isArray(rawTargets)) throw new Error('targets must be an array');
            const nextTargets = rawTargets.map((target, index) => ({
                request_model: cleanOneMillionModelName(String(target.request_model ?? '')),
                channel_id: Number(target.channel_id ?? 0),
                upstream_model: cleanOneMillionModelName(String(target.upstream_model ?? '')),
                priority: clampRoutePriority(Number(target.priority ?? index + 1)),
                weight: 1,
                enabled: target.enabled ?? true,
                billing_model_source: target.billing_model_source ?? 'request_model',
                billing_model_override: cleanOneMillionModelName(target.billing_model_override ?? '') || undefined,
                mode: Number(target.mode) === 1 ? 1 : (Number(target.mode) === SPREAD_TIERED_MODE ? SPREAD_TIERED_MODE : 3),
                fallback_mode: target.fallback_mode ?? 'return_group',
            }));
            setTargets(nextTargets);
            toast.success(t('toast.jsonApplied'));
        } catch (error) {
            toast.error(t('toast.jsonInvalid'), { description: error instanceof Error ? error.message : String(error) });
        }
    };

    return {
        targets, setTargets, saveBusy, jsonText, setJsonText, editingRequestModel,
        confirmCloseOpen, setConfirmCloseOpen, draggingLine, setDraggingLine,
        requestModelListId, editableTargets, canvasRows, setPriorityHover, staleTargetCount,
        editingTargets, modelsForChannel, openRequestEditor, updateTarget, invalid,
        changeCanvasPriority, moveEditorTargetToTop, save, closeRequestEditor,
        editingMode, editingSimpleMode, lineKey, editingLines, setEditingMode,
        setEditingPriority, onLineDragEnd, editingRuleHead, setEditingRuleField,
        channelNameOf, requestCloseEditor, discardRequestEditor, fillJSON,
        advancedRef, openJson, applyJSON,
    };
}

export type RouteTargetsEditorState = ReturnType<typeof useRouteTargetsEditor>;
