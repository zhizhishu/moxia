import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { logger } from '@/lib/logger';

export type BillingModelSource = 'request_model' | 'upstream_model' | 'override_model';
export type RouteFallbackMode = 'none' | 'failover' | 'return_group';
// 系统提示词每层 = 开关 prompt_override_enabled + 位置 prompt_override_mode。
// 旧值 append_system / replace_system 已由后端 migration 026 改成「开 + before」（有文字时）。
/** 系统提示词位置：before = 放在请求自带的系统提示词前面，after = 放在后面。是否生效看 prompt_override_enabled。 */
export type PromptOverrideMode = 'before' | 'after';
/** The rule's target requests, independent of which VIP/SVIP plan is selected. */
export type PromptAudience = 'all' | 'admin_only';

export interface AccessPlanBillingRule {
    id?: number;
    access_plan_id?: number;
    model_name: string;
    multiplier: number;
    enabled?: boolean;
}

export interface AccessPlanRouteTarget {
    id?: number;
    access_plan_id?: number;
    request_model: string;
    channel_id: number;
    upstream_model: string;
    priority: number;
    weight: number;
    enabled: boolean;
    /** 分配方式（JSON number）：3=fill_first 优先（默认，从上往下依次用）；1/6=轮询（6 = 数字大的先用、一样的轮流；1 = 数字全一样）。挂在规则（request_model 级）上。 */
    mode?: number;
    /** 请求模型 rule 级人工优先级覆盖回显：true 表示用户曾手动调整过优先级顺序，系统自动 sync 时锁定不再按渠道 ID 重置。 */
    priority_overridden?: boolean;
    billing_model_source?: BillingModelSource;
    billing_model_override?: string;
    fallback_mode?: RouteFallbackMode;
    system_prompt_override?: string;
    prompt_override_mode?: PromptOverrideMode;
    prompt_override_enabled?: boolean;
    prompt_audience?: PromptAudience;
}

/**
 * 路由规则（request_model 级）的非敏感字段：分配方式、计费口径、fallback 与
 * priority_overridden 锁定，外加这条规则下的目标行。方案页只读这层。
 */
export interface AccessPlanRouteRule {
    id?: number;
    request_model: string;
    /** 3 = fill_first 优先（默认），1 / 6 = 纯轮询 / 分层轮询。 */
    mode?: number;
    billing_model_source?: BillingModelSource;
    billing_model_override?: string;
    fallback_mode?: RouteFallbackMode;
    priority_overridden?: boolean;
    targets?: AccessPlanRouteTarget[];
}

/** 方案所属的路由档案（共享同一份规则）。 */
export interface AccessPlanRouteProfile {
    id: number;
    name?: string;
    rules?: AccessPlanRouteRule[];
}

export interface AccessPlan {
    id: number;
    slug: string;
    display_name: string;
    enabled: boolean;
    is_default: boolean;
    auto_sync_channels?: boolean;
    default_multiplier: number;
    /** 显式成员渠道（access_plan_channels）。归一化后恒为数组；空数组 = 该档还没显式勾过成员。 */
    member_channel_ids: number[];
    /** 所属路由档案及其规则；列表接口给不给都能跑，缺省视为未知。 */
    route_profile?: AccessPlanRouteProfile;
    billing_profile_id?: number;
    system_prompt_override?: string;
    prompt_override_mode?: PromptOverrideMode;
    prompt_override_enabled?: boolean;
    prompt_audience?: PromptAudience;
    sort?: number;
    /** 用户 × 方案 请求限制（next-1129b）：方案层覆盖次数 / 成功数 / TPM / 最大并发数四项，
     *  周期共用设置页全站默认；0 = 这一项跟随全站默认。TPM 固定 60 秒窗口，并发数 = 同时在途请求上限。
     *  只由方案设置弹窗里那几列写。 */
    request_limit_requests?: number;
    request_limit_success?: number;
    request_limit_tpm?: number;
    request_limit_max_concurrent?: number;
    billing_rules: AccessPlanBillingRule[];
    route_targets: AccessPlanRouteTarget[];
    created_at?: number;
    updated_at?: number;
}

type AccessPlanServer = Omit<AccessPlan, 'billing_rules' | 'route_targets' | 'member_channel_ids'> & {
    billing_rules?: AccessPlanBillingRule[] | null;
    route_targets?: AccessPlanRouteTarget[] | null;
    // 旧库/旧接口可能给 null 或干脆不给：归一化时一律落到空数组（= 还没显式勾成员）。
    member_channel_ids?: number[] | null;
};

export type CreateAccessPlanRequest = {
    slug: string;
    display_name: string;
    enabled?: boolean;
    is_default?: boolean;
    default_multiplier?: number;
    sort?: number;
};

/** 方案页保存方案：只管方案本身。系统提示词不在这里改（后端也会保留库里的值）。 */
export type UpdateAccessPlanRequest = Partial<Omit<CreateAccessPlanRequest, 'slug'>> & {
    id: number;
    slug?: string;
    auto_sync_channels?: boolean;
    /** 请求限制的四列：只写这四列（nil/不发 = 不改，0 = 跟随全站默认）。 */
    request_limit_requests?: number;
    request_limit_success?: number;
    request_limit_tpm?: number;
    request_limit_max_concurrent?: number;
};

/** 提示词页的一层系统提示词。没传的字段保留原值；后端只写这三列，不碰路由。 */
export type PromptOverridePatch = {
    system_prompt_override?: string;
    prompt_override_mode?: PromptOverrideMode;
    prompt_override_enabled?: boolean;
    prompt_audience?: PromptAudience;
};

export type UpdateAccessPlanPromptRequest = PromptOverridePatch & { id: number };

/** 路由用「方案 + 请求模型」定位：方案页每次整表保存都会重建规则，规则 id 会变。 */
export type UpdateAccessPlanRoutePromptRequest = PromptOverridePatch & {
    access_plan_id: number;
    request_model: string;
};

export type UpdateAccessPlanBillingRulesRequest = {
    access_plan_id: number;
    default_multiplier: number;
    rules: AccessPlanBillingRule[];
};

export type UpdateAccessPlanRouteTargetsRequest = {
    access_plan_id: number;
    targets: AccessPlanRouteTarget[];
};

/** 逐档勾选成员渠道：整集合替换（后端按此表重建 access_plan_channels）。 */
export type UpdateAccessPlanMemberChannelsRequest = {
    access_plan_id: number;
    channel_ids: number[];
};

const ACCESS_PLAN_LIST_KEY = ['access-plans', 'list'] as const;

/**
 * 把保存接口返回的最新方案同步写回列表缓存（有序 upsert）。
 *
 * 为什么必须同步写、不能只 invalidate：保存成功的那个 mutation 一返回，方案页的编辑器
 * 就立刻按「服务端已是最新」重置本地状态，而列表缓存要等异步 refetch 落地才更新。中间
 * 这一帧里 props.plan 还是旧优先级，编辑器会把本地 targets 按旧缓存“重新同步”一遍，
 * 用户接着点 +/- 就把旧优先级写脏进库。这里先把返回值写进缓存，refetch 只当作二次确认。
 *
 * 规则：缓存还没有（undefined）就原样返回，不替应用凭空造一个空列表；id 命中就地替换
 * （保持顺序、其他元素引用不变、不改入参、返回新数组）；未命中追加到末尾。
 */
export function upsertAccessPlanInList(
    list: AccessPlanServer[] | undefined,
    updated: AccessPlanServer,
): AccessPlanServer[] | undefined {
    if (!list) return undefined;
    const index = list.findIndex((plan) => plan.id === updated.id);
    if (index < 0) return [...list, updated];
    const next = list.slice();
    next[index] = updated;
    return next;
}

/** 保存接口真的返回了一个带 id 的方案（而不是错误 envelope / null）。 */
function isAccessPlanServer(value: unknown): value is AccessPlanServer {
    return typeof value === 'object' && value !== null && typeof (value as { id?: unknown }).id === 'number';
}

/** 方案写接口的统一收尾：先同步写缓存（立即可见），再 invalidate 做一次异步核对。 */
function syncAccessPlanCache(
    queryClient: ReturnType<typeof useQueryClient>,
    data: AccessPlanServer,
) {
    if (isAccessPlanServer(data)) {
        queryClient.setQueryData<AccessPlanServer[]>(ACCESS_PLAN_LIST_KEY, (prev) => upsertAccessPlanInList(prev, data));
    }
    invalidateAccessPlans(queryClient);
}

function normalizeAccessPlan(plan: AccessPlanServer): AccessPlan {
    return {
        ...plan,
        default_multiplier: plan.default_multiplier ?? 1,
        billing_rules: plan.billing_rules ?? [],
        route_targets: plan.route_targets ?? [],
        member_channel_ids: plan.member_channel_ids ?? [],
    };
}

function invalidateAccessPlans(queryClient: ReturnType<typeof useQueryClient>) {
    queryClient.invalidateQueries({ queryKey: ACCESS_PLAN_LIST_KEY });
}

export function useAccessPlanList(options?: { enabled?: boolean }) {
    return useQuery({
        queryKey: ACCESS_PLAN_LIST_KEY,
        queryFn: () => apiClient.get<AccessPlanServer[]>('/api/v1/access-plan/list'),
        select: (data) => data.map(normalizeAccessPlan),
        enabled: options?.enabled ?? true,
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

export function useCreateAccessPlan() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: CreateAccessPlanRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/create', data)
        ),
        onSuccess: (data) => {
            logger.log('Access plan created:', data);
            invalidateAccessPlans(queryClient);
        },
        onError: (error) => {
            logger.error('Access plan create failed:', error);
        },
    });
}

export function useUpdateAccessPlan() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/update', data)
        ),
        onSuccess: (data) => {
            logger.log('Access plan updated:', data);
            syncAccessPlanCache(queryClient, data);
        },
        onError: (error) => {
            logger.error('Access plan update failed:', error);
        },
    });
}

export function useUpdateAccessPlanPrompt() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanPromptRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/prompt/update', data)
        ),
        onSuccess: (data) => syncAccessPlanCache(queryClient, data),
        onError: (error) => {
            logger.error('Access plan prompt update failed:', error);
        },
    });
}

export function useUpdateAccessPlanRoutePrompt() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanRoutePromptRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/route-prompt/update', data)
        ),
        onSuccess: (data) => syncAccessPlanCache(queryClient, data),
        onError: (error) => {
            logger.error('Access plan route prompt update failed:', error);
        },
    });
}

export function useDeleteAccessPlan() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (id: number) => apiClient.delete<null>(`/api/v1/access-plan/delete/${id}`),
        onSuccess: () => {
            logger.log('Access plan deleted');
            invalidateAccessPlans(queryClient);
        },
        onError: (error) => {
            logger.error('Access plan delete failed:', error);
        },
    });
}

export function useUpdateAccessPlanBillingRules() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanBillingRulesRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/billing-rule/update', data)
        ),
        onSuccess: (data) => {
            logger.log('Access plan billing updated:', data);
            syncAccessPlanCache(queryClient, data);
        },
        onError: (error) => {
            logger.error('Access plan billing update failed:', error);
        },
    });
}

export function useUpdateAccessPlanMemberChannels() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanMemberChannelsRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/member-channels/update', data)
        ),
        onSuccess: (data) => {
            logger.log('Access plan member channels updated:', data);
            syncAccessPlanCache(queryClient, data);
        },
        onError: (error) => {
            logger.error('Access plan member channels update failed:', error);
        },
    });
}

export function useUpdateAccessPlanRouteTargets() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: UpdateAccessPlanRouteTargetsRequest) => (
            apiClient.post<AccessPlanServer>('/api/v1/access-plan/route-target/update', data)
        ),
        onSuccess: (data) => {
            logger.log('Access plan routes updated:', data);
            syncAccessPlanCache(queryClient, data);
        },
        onError: (error) => {
            logger.error('Access plan routes update failed:', error);
        },
    });
}
