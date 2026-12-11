import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';

export type RedTeamCase = {
    id: string;
    name: string;
    prompt: string;
    expected: string;
    max_tokens: number;
};
export type RedTeamConfig = {
    enabled: boolean;
    cases: RedTeamCase[];
};
export type RedTeamRun = {
    id: number;
    created_at: string;
    channel_id: number;
    channel_name: string;
    request_model: string;
    /** 模拟方案：0 或缺失 = 仅测渠道（不叠加任何方案提示词）。 */
    plan_id?: number;
    /** 运行当时的方案展示名快照；仅测渠道时后端可以不给。 */
    plan_name?: string;
    /** 本次实际命中的提示词来源（方案层 + 渠道层）；空数组 = 一条都没命中。 */
    applied_prompt_sources?: string[];
    case_id: string;
    case_name: string;
    prompt_text: string;
    expected_text: string;
    response_text: string;
    response_clipped: boolean;
    status: 'running' | 'done' | 'failed';
    verdict: 'matched' | 'not_matched' | 'unscored';
    error_message: string;
    duration_ms: number;
    input_tokens: number;
    output_tokens: number;
};

const BASE = '/api/v1/redteam-lab';
export const blankRedTeamConfig = (): RedTeamConfig => ({ enabled: false, cases: [] });

export function useRedTeamConfig(enabled: boolean) {
    return useQuery({
        queryKey: ['redteam-lab', 'config'],
        queryFn: () => apiClient.get<RedTeamConfig>(`${BASE}/config`),
        enabled,
    });
}
export function useRedTeamHistory(enabled: boolean) {
    return useQuery({
        queryKey: ['redteam-lab', 'runs'],
        queryFn: () => apiClient.get<RedTeamRun[]>(`${BASE}/runs`),
        enabled,
    });
}
export function useSaveRedTeamConfig() {
    const cache = useQueryClient();
    return useMutation({
        mutationFn: (data: RedTeamConfig) => apiClient.put<RedTeamConfig>(`${BASE}/config`, data),
        onSuccess: (saved) => cache.setQueryData(['redteam-lab', 'config'], saved),
    });
}
export type RedTeamRunRequest = {
    case_id: string;
    channel_id: number;
    model: string;
    confirm_cost: boolean;
    /** 模拟方案：0/缺省 = 仅测渠道。 */
    plan_id?: number;
};
export function useRunRedTeamCase() {
    const cache = useQueryClient();
    return useMutation({
        mutationFn: (request: RedTeamRunRequest) => apiClient.post<RedTeamRun>(`${BASE}/run`, request),
        onSettled: () => { void cache.invalidateQueries({ queryKey: ['redteam-lab', 'runs'] }); },
    });
}

/** 只读策略预览：plan_id 必须 > 0（0 = 仅渠道，不需要请求预览）。 */
export type RedTeamPolicyPreviewRequest = {
    plan_id: number;
    channel_id: number;
    model: string;
};
/** 这一次真实请求会叠加什么：命中的提示词来源 + 脱敏/审查开关。只读，不改任何配置。 */
export type RedTeamPolicyPreview = {
    plan_id: number;
    plan_name: string;
    channel_id: number;
    channel_name: string;
    model: string;
    prompt_sources: string[];
    prompt_count: number;
    redact_enabled: boolean;
    redact_global_enabled: boolean;
    audit_enabled: boolean;
};
/**
 * 预览是 POST（要带 body），语义只读：不发上游请求、不写配置。
 * 键里带上 plan_id / channel_id / model：换一个模拟范围就换一份缓存，不会把 A 的结论套到 B 上。
 * 没有渠道或没选模型时不发请求（否则每次打开面板都白打一发）。
 */
export function useRedTeamPolicyPreview(request: RedTeamPolicyPreviewRequest, enabled: boolean) {
    return useQuery({
        queryKey: ['redteam-lab', 'policy-preview', request.plan_id, request.channel_id, request.model],
        queryFn: () => apiClient.post<RedTeamPolicyPreview>(`${BASE}/policy-preview`, request),
        enabled: enabled && request.channel_id > 0 && request.model.trim().length > 0,
    });
}
