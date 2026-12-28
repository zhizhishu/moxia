'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { DropResult } from '@hello-pangea/dnd';
import { type AccessPlan, type AccessPlanRouteTarget, useUpdateAccessPlanRouteTargets } from '@/api/endpoints/access-plan';
import { toast } from '@/components/common/Toast';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { routeTargetsServerVersion, shouldResyncRouteTargetsFromProp } from '../canvas-viewport';
import { applyFrozenOrder, captureOrder, createLatestSaveQueue, decideDialogClose, FROZEN_ORDER_IDLE_MS, sameDraft, shouldReleaseFrozenOrder, type FrozenOrder, type SaveOutcome } from '../edit-state';
import { activeRouteTargets, apiErrorMessage, buildChannelModelIndex, clampRoutePriority, cleanRouteTargetModels, groupedRouteTargets, isSpreadMode, mapRule, moveRouteTargetToTop, normalizeRouteMode, routeRuleDefaults, routeRuleHead, routeRuleLevelPatch, SPREAD_TIERED_MODE, spreadModeValue, withoutPromptFields } from '../helpers';
import { serializeRouteTargets } from '../json-editor-helpers';
import { disabledRouteTargetChannelIds, splitRouteTargetsByChannel } from '../route-members';
import { displayPriority, moveItem, renumberFirst, setRotatePriority, simpleModeOf, sortByTryOrder, switchToFirst, switchToRotate, type SimpleRouteMode } from '../route-mode';
import { accessPlanText } from '../text';
import type { AccessPlanRouteSaveResult, ChannelModelMapping, RouteChannelModel, RouteSaveJob } from '../types';

export type RouteTargetsEditorProps = {
    configError?: boolean;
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
    const [saveFailed, setSaveFailed] = useState(false);
    const localDirty = useMemo(() => !sameDraft(targets, baseline), [targets, baseline]);
    // 服务器数据变了就以服务器为准重置本地 targets（见 routeTargetsServerVersion 的说明：
    // 父级 key 里的 updated_at 后端从不返回，原来那套刷新从未生效）。原地同步，画布节点按同 id 更新、视口不动。
    // 保存在路上或本地有没保存的改动时不重置，免得列表回刷把正在改的东西冲掉。
    const serverVersion = useMemo(() => routeTargetsServerVersion(plan), [plan]);
    const [observedPropVersion, setObservedPropVersion] = useState(serverVersion);
    const [syncedServerVersion, setSyncedServerVersion] = useState(serverVersion);
    if (shouldResyncRouteTargetsFromProp(observedPropVersion, serverVersion, syncedServerVersion, saveBusy, localDirty)) {
        const fresh = plan.route_targets.map(cleanRouteTargetModels);
        setSaveFailed(false);
        setObservedPropVersion(serverVersion);
        setSyncedServerVersion(serverVersion);
        setTargets(fresh);
        setBaseline(fresh);
    } else if (observedPropVersion !== serverVersion && syncedServerVersion === serverVersion) {
        setObservedPropVersion(serverVersion);
    }
    const [jsonText, setJsonText] = useState(() => serializeRouteTargets(targets));
    const [jsonSource, setJsonSource] = useState(jsonText);
    const jsonDirty = jsonText !== jsonSource;
    // 未编辑的 JSON 跟随真实草稿；用户哪怕把框清空，也不能被自动回填覆盖。
    useEffect(() => {
        if (jsonText !== jsonSource) return;
        const current = serializeRouteTargets(targets);
        if (current !== jsonSource) {
            setJsonText(current);
            setJsonSource(current);
        }
    }, [targets, jsonText, jsonSource]);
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
    // 规则也一并传进去：一行目标都没有的规则同样要占一行（emptyRule），否则渠道退订后模型直接从画布消失。
    const sortedCanvasRows = useMemo(
        () => groupedRouteTargets(targets, plan.route_profile?.rules ?? [], editableTargets),
        [targets, plan, editableTargets]
    );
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
    // 已存规则的元数据（route_profile.rules）：一条规则可能一行目标都没有，口径只能从这里取。
    const editingRule = useMemo(() => (
        editingRequestKey
            ? (plan.route_profile?.rules ?? []).find((rule) => cleanOneMillionModelName(rule.request_model).toLowerCase() === editingRequestKey)
            : undefined
    ), [plan, editingRequestKey]);
    // 规则还没有目标行时先改的 mode / fallback 记在这里，等用户加进第一个渠道再一起落到新行上。
    const [ruleSeed, setRuleSeed] = useState<Partial<AccessPlanRouteTarget> | null>(null);
    const editingRuleHead = editingTargets[0] ?? routeRuleHead(editingRule, ruleSeed);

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
        setRuleSeed(null);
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

    // save() submits the complete draft (disabled-channel rows included raw), so validation
    // must cover every outgoing row. editableTargets already filters out stale targets,
    // which would let a stale target with malformed fields slip past the gate and fail
    // with a backend 400.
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
        //
        // 停用渠道的草稿行必须原样随整表发出：后端保存会先删光规则/目标，再只按 submitted
        // targets 重建；把它们排除会删掉「只有停用渠道」的 request_model 及其 mode / 计费 /
        // fallback 配置。raw 行不做任何归一化，只经 withoutPromptFields 做既有字段过滤。
        const { normalized: editableRows, raw: rawRows } = splitRouteTargetsByChannel(
            nextTargets,
            disabledRouteTargetChannelIds(nextTargets, channels),
        );
        const groups = new Map<string, AccessPlanRouteTarget[]>();
        editableRows.forEach((target) => {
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
                targets: [
                    ...normalizedTargets.map((target, index) => ({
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
                    ...rawRows.map((target) => withoutPromptFields(target)),
                ],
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
        // Remember acknowledgements even when the next change is queued.
        // A later failure must restore the last accepted priority, not the original.
        if (outcome.superseded) {
            if (outcome.ok) {
                const accepted = (outcome.value.route_targets ?? []).map(cleanRouteTargetModels);
                baselineRef.current = accepted;
                setBaseline(accepted);
            }
            return;
        }
        setSaveFailed(!outcome.ok);
        const job = outcome.payload;
        // 发出去之后本地又改了（比如保存在路上时打开弹窗改了东西）：只更新 baseline，不冲掉本地。
        const untouchedSince = sameDraft(targetsRef.current, job.sourceTargets);
        if (outcome.ok) {
            // 成功回包就是服务端真相：不拿回包缺的行去补草稿（那会造出服务端已删的幽灵行）。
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
        setRuleSeed(null);
    };

    // ── 编辑弹窗：分配方式 / 顺序 / 数字 —— 都是规则级的，改的是整条规则 ──
    // 分配方式优先看草稿里的目标行；这条规则还没有目标行时退回规则元数据（含本次弹窗里先改过的 seed）。
    const editingMode = normalizeRouteMode(editingTargets.find((target) => target.mode !== undefined)?.mode ?? editingRuleHead?.mode);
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
        // 还没有目标行可改：把选择记进 seed，加第一个渠道时按它建行（和 switchToFirst/Rotate 同口径）。
        if (editingTargets.length === 0) setRuleSeed((seed) => ({ ...seed, ...(next === 'first' ? { mode: 3, priority_overridden: true } : { mode: 1, priority_overridden: false }) }));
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
    const setEditingRuleField = (patch: Partial<AccessPlanRouteTarget>) => {
        // 规则级字段：有目标行就直接改这些行；一行都没有时先记 seed，等第一行建出来再带上。
        if (editingTargets.length === 0) setRuleSeed((seed) => ({ ...seed, ...routeRuleLevelPatch(patch) }));
        updateEditingRule((group) => group.map((target) => ({ ...target, ...patch })));
    };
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

    const fillJSON = () => {
        const current = serializeRouteTargets(targetsRef.current);
        setJsonText(current);
        setJsonSource(current);
    };
    const ensureJSON = () => {
        if (!jsonDirty) fillJSON();
    };
    const advancedRef = useRef<HTMLDetailsElement>(null);
    const openJson = () => {
        ensureJSON();
        const node = advancedRef.current;
        if (node) {
            node.open = true;
            node.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        }
    };
    // 这里只接收编辑器已经严格校验并确认预览的结果；仍须点「保存」才提交后端。
    const applyJSON = (nextTargets: AccessPlanRouteTarget[]) => {
        const keyOf = (target: AccessPlanRouteTarget) => JSON.stringify([
            cleanOneMillionModelName(target.request_model).toLowerCase(), target.channel_id,
            cleanOneMillionModelName(target.upstream_model).toLowerCase(),
        ]);
        const existing = new Map(targetsRef.current.map((target) => [keyOf(target), target]));
        const next = nextTargets.map((target) => {
            const old = existing.get(keyOf(target));
            return old ? { ...target, id: old.id, access_plan_id: old.access_plan_id } : target;
        });
        setTargets(next);
        const current = serializeRouteTargets(next);
        setJsonText(current);
        setJsonSource(current);
        toast.success(t('toast.jsonApplied'));
    };

    return {
        targets, setTargets, saveBusy, saveFailed, localDirty, jsonText, setJsonText, jsonDirty, editingRequestModel,
        confirmCloseOpen, setConfirmCloseOpen, draggingLine, setDraggingLine,
        requestModelListId, editableTargets, canvasRows, setPriorityHover, staleTargetCount,
        editingTargets, modelsForChannel, openRequestEditor, updateTarget, invalid,
        changeCanvasPriority, moveEditorTargetToTop, save, closeRequestEditor,
        editingMode, editingSimpleMode, lineKey, editingLines, setEditingMode,
        setEditingPriority, onLineDragEnd, editingRuleHead, setEditingRuleField,
        newTargetDefaults: routeRuleDefaults(editingRuleHead),
        channelNameOf, requestCloseEditor, discardRequestEditor, fillJSON,
        advancedRef, openJson, ensureJSON, applyJSON,
    };
}

export type RouteTargetsEditorState = ReturnType<typeof useRouteTargetsEditor>;
