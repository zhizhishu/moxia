import type { Edge } from '@xyflow/react';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import { cleanOneMillionModelName } from '@/lib/model-aliases';
import { BAND_HEADER_H, BAND_PAD, BAND_W, BAND_X, FAMILY_GAP, PLAN_H, PLAN_W, PLAN_X, REQ_H, REQ_W, REQ_X, ROW_GAP, TGT_GAP, TGT_H, TGT_W, TGT_X, TOP_PAD } from './flow-layout';
import type { FlowNode, RouteCanvasRow, TargetRole } from './flow-types';
import { billingModelName, effectiveMultiplier, isSpreadMode } from './helpers';
import { groupRowsByFamily, modelFamilyKey } from './model-family';
import { laneKey } from './canvas-activity';
import { displayPriority, tryLevels } from './route-mode';
import { accessPlanText } from './text';
import type { ChannelModelMapping } from './types';

// Display only: match the channel's repeated [1m] suffix handling.
function routeModelLabel(model: string) {
    const trimmed = model.trim();
    const base = trimmed.replace(/(?:\[1m\]\s*)+$/i, '').trim();
    if (!base || base === trimmed) return trimmed;
    if (base.toLowerCase() === 'claude-opus') return 'claude-opus-4-8';
    return cleanOneMillionModelName(base + '[1m]');
}

// Configured routing roles, not live traffic. The visible position (including a frozen
// position during editing) says nothing about who is primary or rotates at that tier.
function rolesForRule(row: RouteCanvasRow) {
    const roles = new Map<RouteCanvasRow['targets'][number], TargetRole>();
    tryLevels(row.ruleTargets ?? row.targets, row.mode).forEach((level, index) => {
        const role = index === 0
            ? (level.length > 1 ? 'primaryRotation' : 'primary')
            : (level.length > 1 ? 'backupRotation' : 'backup');
        for (const target of level) roles.set(target, role);
    });
    return roles;
}

// 手动三列布局：方案(左) → 家族彩色带(内含 请求列 + 目标列对齐)；连线由 React Flow 绑接口自动跟随
export function buildRouteFlow(
    plan: AccessPlan,
    rows: RouteCanvasRow[],
    channelNameByID: Map<number, string>,
    onEditRequest: (requestModel: string) => void,
    channelMappings: ChannelModelMapping[] = [],
    onPriorityChange?: (targetId: number, priority: number) => void,
    onPriorityHover?: (hovering: boolean) => void,
): { nodes: FlowNode[]; edges: Edge[] } {
    const nodes: FlowNode[] = [];
    const edges: Edge[] = [];
    const planId = 'plan';
    // 只画真正有线路的行：空规则（渠道退订 / 老数据）整条收在顶栏的待配渠道入口里，
    // 这里必须在分组前丢掉，否则会留下孤立的请求节点和一条空家族带。调用方传完整 rows 也一样。
    const boundRows = rows.filter((row) => row.targets.length > 0);
    // 既没有线路也没有独立映射：返回空图，不留一张只剩方案节点的伪图（调用方据此进空态）。
    if (boundRows.length === 0 && channelMappings.length === 0) return { nodes: [], edges: [] };
    const groups = groupRowsByFamily(boundRows);
    let y = TOP_PAD;

    for (const group of groups) {
        const bandTop = y;
        let rowY = bandTop + BAND_HEADER_H + BAND_PAD;
        for (const row of group.rows) {
            const reqId = `req:${row.requestKey || row.requestModel}`;
            const nT = row.targets.length;
            // 分组前已经丢掉空行，走到这里的行至少有一个目标，行高不再需要「空行也要占一格」的兵底。
            const targetsH = nT * TGT_H + (nT - 1) * TGT_GAP;
            const rowH = Math.max(REQ_H, targetsH);
            // These are display annotations only. Compute against the complete
            // rule so filtering out a backup cannot turn its peer into a primary.
            const rates = new Set((row.ruleTargets ?? row.targets).map(target =>
                effectiveMultiplier(plan, billingModelName(target)).multiplier));
            const sharedRate = nT > 1 && rates.size === 1 ? rates.values().next().value : undefined;
            const defaultRate = plan.default_multiplier ?? 1;
            nodes.push({
                id: reqId,
                type: 'request',
                position: { x: REQ_X, y: rowY + (rowH - REQ_H) / 2 },
                zIndex: 1,
                data: {
                    requestModel: routeModelLabel(row.requestModel),
                    sharedMultiplier: sharedRate !== defaultRate ? sharedRate : undefined,
                    family: modelFamilyKey(row.requestModel),
                    // 行级 mode 来自分组（同一条规则只有一份）。
                    mode: row.mode,
                    // Stable scalar + shared callback: avoid per-row arrow functions so memoized nodes skip re-render on pan/zoom.
                    editTarget: row.requestKey ? row.requestModel : '',
                    onEditRequest,
                },
                width: REQ_W,
                height: REQ_H,
            });
            edges.push({
                id: `edge:${planId}:${reqId}`,
                source: planId,
                target: reqId,
                type: 'default',
                style: { stroke: 'var(--primary)', strokeWidth: 1.5, strokeOpacity: 0.5 },
            });
            const rowMode = row.mode;
            const isFillFirstMode = !isSpreadMode(rowMode);
            const roles = rolesForRule(row);
            const startY = rowY + (rowH - targetsH) / 2;
            row.targets.forEach((target, targetIndex) => {
                const tgtId = `tgt:${reqId}:${target.id ?? targetIndex}`;
                const channelName = channelNameByID.get(target.channel_id) ?? `#${target.channel_id}`;
                const billing = effectiveMultiplier(plan, billingModelName(target));
                const role = roles.get(target) ?? 'disabled';
                const backup = role === 'backup' || role === 'backupRotation';
                nodes.push({
                    id: tgtId,
                    type: 'target',
                    position: { x: TGT_X, y: startY + targetIndex * (TGT_H + TGT_GAP) },
                    zIndex: 1,
                    width: TGT_W,
                    height: TGT_H,
                    data: {
                        channelName,
                        channelId: target.channel_id,
                        targetId: target.id,
                        laneId: reqId,
                        priority: displayPriority(target, rowMode),
                        orderIndex: row.ranks?.[targetIndex] ?? targetIndex + 1,
                        role,
                        activityKey: laneKey(row.requestModel, target.channel_id, target.upstream_model ?? ''),
                        fillFirst: isFillFirstMode,
                        spreadFamily: !isFillFirstMode,
                        upstreamModel: routeModelLabel(target.upstream_model || ''),
                        enabled: target.enabled,
                        multiplier: billing.multiplier,
                        showMultiplier: sharedRate == null && billing.multiplier !== defaultRate,
                        onPriorityChange,
                        onPriorityHover,
                    },
                });
                edges.push({
                    id: `edge:${reqId}:${tgtId}`,
                    source: reqId,
                    target: tgtId,
                    type: 'default',
                    style: role === 'disabled'
                        ? { stroke: 'var(--muted-foreground)', strokeWidth: 1.25, strokeOpacity: 0.42, strokeDasharray: '4 4' }
                        : backup
                            ? { stroke: 'var(--primary)', strokeWidth: 1.5, strokeOpacity: 0.72, strokeDasharray: '7 4' }
                            : { stroke: 'var(--primary)', strokeWidth: 2, strokeOpacity: 0.9 },
                });
            });
            rowY += rowH + ROW_GAP;
        }
        const bandHeight = (rowY - ROW_GAP) - bandTop + BAND_PAD;
        nodes.push({
            id: `band:${group.key}`,
            type: 'familyBand',
            position: { x: BAND_X, y: bandTop },
            zIndex: 0,
            selectable: false,
            draggable: false,
            width: BAND_W,
            height: bandHeight,
            data: { family: group.key, label: group.label, modelCount: group.rows.length, targetCount: group.targetTotal, width: BAND_W, height: bandHeight },
        });
        y = (rowY - ROW_GAP) + FAMILY_GAP;
    }

    const totalHeight = Math.max(PLAN_H, (y - FAMILY_GAP) - TOP_PAD);
    nodes.push({
        id: planId,
        type: 'plan',
        position: { x: PLAN_X, y: TOP_PAD + (totalHeight - PLAN_H) / 2 },
        zIndex: 1,
        width: PLAN_W,
        height: PLAN_H,
        data: { slug: plan.slug, name: plan.display_name || plan.slug, multiplier: plan.default_multiplier ?? 1 },
    });

    // ── 渠道模型映射带：追加在方案路由家族带之后，独立不连方案节点（只读展示）──
    // 上面的 totalHeight / 方案节点定位只依赖路由家族带，本段纯追加、不回改任何路由布局。
    if (channelMappings.length > 0) {
        const bandTop = y; // y 已在最后一条家族带底部下方留了 FAMILY_GAP（无家族带时为 TOP_PAD）
        let rowY = bandTop + BAND_HEADER_H + BAND_PAD;
        const rowH = Math.max(REQ_H, TGT_H);
        for (const mapping of channelMappings) {
            const fromId = `map-from:${mapping.channelId}:${mapping.fromModel}`;
            const toId = `map-to:${mapping.channelId}:${mapping.fromModel}`;
            nodes.push({
                id: fromId,
                type: 'mapFrom',
                position: { x: REQ_X, y: rowY + (rowH - REQ_H) / 2 },
                zIndex: 1,
                width: REQ_W,
                height: REQ_H,
                data: { fromModel: mapping.fromModel },
            });
            nodes.push({
                id: toId,
                type: 'mapTo',
                position: { x: TGT_X, y: rowY + (rowH - TGT_H) / 2 },
                zIndex: 1,
                width: TGT_W,
                height: TGT_H,
                data: {
                    channelName: mapping.channelName,
                    channelId: mapping.channelId,
                    toModel: mapping.toModel,
                    // 停用渠道的映射不在这里静默丢掉（那会让它们彻底看不见）；交给 MapToCard 画成灰卡 + 「已停用」。
                    // 字段缺失时按「启用」算：旧数据 / 旧调用点不该让整行变灰。
                    enabled: mapping.channelEnabled !== false,
                },
            });
            edges.push({
                id: `edge:${fromId}:${toId}`,
                source: fromId,
                target: toId,
                type: 'default',
                style: { stroke: '#06b6d4', strokeWidth: 1.5, strokeOpacity: 0.5 },
            });
            rowY += rowH + ROW_GAP;
        }
        const bandHeight = (rowY - ROW_GAP) - bandTop + BAND_PAD;
        nodes.push({
            id: 'band:channel-mapping',
            type: 'channelMapBand',
            position: { x: BAND_X, y: bandTop },
            zIndex: 0,
            selectable: false,
            draggable: false,
            width: BAND_W,
            height: bandHeight,
            data: { label: accessPlanText('routes.redirectBand'), count: channelMappings.length, width: BAND_W, height: bandHeight },
        });
    }

    return { nodes, edges };
}
