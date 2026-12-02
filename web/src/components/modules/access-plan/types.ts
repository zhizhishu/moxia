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
export type ChannelModelMapping = { channelId: number; channelName: string; fromModel: string; toModel: string };
