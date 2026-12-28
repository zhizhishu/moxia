import type { Node } from '@xyflow/react';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { ModelFamilyKey } from './model-family';
import type { ChannelModelMapping, RouteChannelModel, RouteTargetGroup } from './types';

export type PlanNodeData = { slug: string; name: string; multiplier: number };
export type RequestNodeData = {
    requestModel: string;
    sharedMultiplier?: number;
    family: ModelFamilyKey;
    mode?: number;
    /** Stable edit target; shared callback avoids per-node closures that bust memo on pan/zoom. */
    editTarget: string;
    onEditRequest: (requestModel: string) => void;
};
/** A filtered canvas row still knows the members of its complete rule. */
export type RouteCanvasRow = RouteTargetGroup & { ruleTargets?: RouteTargetGroup['targets'] };
export type TargetRole = 'primary' | 'backup' | 'primaryRotation' | 'backupRotation' | 'disabled';

export type TargetNodeData = {
    channelName: string;
    channelId: number;
    targetId?: number;
    laneId: string;
    priority: number;
    orderIndex: number;
    role: TargetRole;
    activityKey?: string;
    activity?: import('./canvas-activity').AttemptMark;
    fillFirst: boolean;
    // 轮询家族（纯轮询或分层轮询）：显示数字 + −/+ 步进器，数字越大越先尝试。
    spreadFamily: boolean;
    upstreamModel: string;
    enabled: boolean;
    multiplier: number;
    showMultiplier?: boolean;
    onPriorityChange?: (targetId: number, priority: number) => void;
    /** 鼠标停在 +/− 上：冻结的排序先不放开（触屏没有悬停，松手即算离开）。 */
    onPriorityHover?: (hovering: boolean) => void;
};
export type FamilyBandData = { family: ModelFamilyKey; label: string; modelCount: number; targetCount: number; width: number; height: number };
export type MapFromNodeData = { fromModel: string };
/** enabled = 这条映射所在渠道还开着；停用的映射照旧画出来，但整卡灰掉（见 MapToCard）。 */
export type MapToNodeData = { channelName: string; channelId: number; toModel: string; enabled: boolean };
export type ChannelMapBandData = { label: string; count: number; width: number; height: number };

export type PlanFlowNode = Node<PlanNodeData, 'plan'>;
export type RequestFlowNode = Node<RequestNodeData, 'request'>;
export type TargetFlowNode = Node<TargetNodeData, 'target'>;
export type FamilyBandFlowNode = Node<FamilyBandData, 'familyBand'>;
export type MapFromFlowNode = Node<MapFromNodeData, 'mapFrom'>;
export type MapToFlowNode = Node<MapToNodeData, 'mapTo'>;
export type ChannelMapBandFlowNode = Node<ChannelMapBandData, 'channelMapBand'>;
export type FlowNode =
    | PlanFlowNode | RequestFlowNode | TargetFlowNode | FamilyBandFlowNode
    | MapFromFlowNode | MapToFlowNode | ChannelMapBandFlowNode;

export type RouteFlowCanvasProps = {
    plan: AccessPlan;
    /** 全量规则行（含一行目标都没有的待配行）：画布自己按 targets.length 分成已绑定 / 待配两拨。 */
    rows: RouteTargetGroup[];
    channels: Array<{ id: number; name: string; enabled: boolean }>;
    channelMappings: ChannelModelMapping[];
    modelNames: string[];
    channelModels: RouteChannelModel[];
    channelModelsReady: boolean;
    onEditRequest: (requestModel: string) => void;
    onPriorityChange?: (targetId: number, priority: number) => void;
    onPriorityHover?: (hovering: boolean) => void;
    onOpenJson?: () => void;
    /** 画布顶栏唯一的保存入口：上层传 () => save()，别把 MouseEvent 当成 success 回调漏进去。 */
    onSave?: () => void;
    /** 原编辑器顶栏同一条口径：invalid || saveBusy。 */
    saveDisabled?: boolean;
    saveBusy?: boolean;
    draft?: boolean;
    saveFailed?: boolean;
    configError?: boolean;
    /** 已失效（渠道已删除或不再提供该模型）的线路数：原编辑器顶栏说，现在只在画布顶栏说一次。 */
    staleTargetCount?: number;
};

export type RouteViewMode = 'all' | 'channel' | 'mapping';
