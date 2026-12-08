import type { AccessPlanRouteTarget, useUpdateAccessPlanRouteTargets } from '@/api/endpoints/access-plan';
import type { groupedRouteTargets } from './helpers';

export type UpdateRoutesPayload = Parameters<ReturnType<typeof useUpdateAccessPlanRouteTargets>['mutateAsync']>[0];
export type AccessPlanRouteSaveResult = Awaited<ReturnType<ReturnType<typeof useUpdateAccessPlanRouteTargets>['mutateAsync']>>;
export type RouteSaveJob = {
    payload: UpdateRoutesPayload;
    /** 这次整表是从哪份本地 targets 来的：回包时本地还是它，才拿回包覆盖本地。 */
    sourceTargets: AccessPlanRouteTarget[];
    successMessage: string;
    onSuccess?: () => void;
    restoreOnError: boolean;
};

export type RouteTargetGroup = ReturnType<typeof groupedRouteTargets>[number];
export type RouteChannelModel = { channel_id: number; name: string; enabled?: boolean };
/** 渠道里的模型重定向行（只读展示）。channelEnabled 取自渠道自身的启停：停用渠道的映射
 *  画布上要显式画成灰卡 + 「已停用」，绝不能和启用的映射一样亮着绿点。 */
export type ChannelModelMapping = { channelId: number; channelName: string; fromModel: string; toModel: string; channelEnabled: boolean };
