import type { Node } from '@xyflow/react';
import type { FlowNode, RequestNodeData, TargetNodeData } from './flow-types';
import { FAMILY_HEX } from './model-family';

// —— 手动布局尺寸/坐标（复刻旧版三列对齐）——
export const PLAN_W = 200, PLAN_H = 92;
export const REQ_W = 244, REQ_H = 84;
export const TGT_W = 430, TGT_H = 68;
export const PLAN_X = 0;
export const BAND_X = 300;
export const BAND_PAD = 16;
export const BAND_HEADER_H = 40;
export const REQ_X = BAND_X + BAND_PAD;
export const TGT_X = REQ_X + REQ_W + 76;
export const BAND_W = (TGT_X + TGT_W + BAND_PAD) - BAND_X;
export const ROW_GAP = 16;
export const TGT_GAP = 10;
export const FAMILY_GAP = 26;
export const TOP_PAD = 8;

export function miniMapNodeColor(node: Node): string {
    if (node.type === 'familyBand' || node.type === 'channelMapBand') return 'transparent';
    if (node.type === 'plan') return '#3b82f6';
    if (node.type === 'request' || node.type === 'mapFrom') {
        const fam = (node.data as Partial<RequestNodeData>).family;
        return fam ? FAMILY_HEX[fam] : '#f59e0b';
    }
    if (node.type === 'mapTo') return '#10b981';
    const enabled = (node.data as Partial<TargetNodeData>).enabled;
    return enabled ? '#10b981' : '#94a3b8';
}

export function flowNodeSize(node: FlowNode): { w: number; h: number } {
    if (node.type === 'plan') return { w: PLAN_W, h: PLAN_H };
    if (node.type === 'request' || node.type === 'mapFrom') return { w: REQ_W, h: REQ_H };
    if (node.type === 'target' || node.type === 'mapTo') return { w: TGT_W, h: TGT_H };
    return { w: node.data.width, h: node.data.height };
}
