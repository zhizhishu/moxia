import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';

export type DriftRepeats = 1 | 2;

export interface DriftPlanResponse {
    kind: 'drift_check';
    enabled: boolean;
    suite_id: string;
    suite_sha256: string;
    questions: 12;
    repeats: DriftRepeats;
    planned_calls: number;
    want_logprobs: boolean;
    logprobs_protocol_supported: boolean;
    timeout_seconds: number;
    billing_note: string;
}

export interface DriftJobSummary {
    suite_id: string;
    repeats: DriftRepeats;
    want_logprobs: boolean;
    requested_model: string;
    upstream_model: string;
    execution: string;
    planned_calls: number;
    started_calls: number;
    passed: number;
    total: number;
    invalid: number;
    failed: number;
    pass_rate: number;
    logprobs_status: string;
    result_id: number;
}

export interface EnqueueDriftInput {
    channel_id: number;
    kind: 'drift_check';
    models: [string];
    drift: { repeats: DriftRepeats; want_logprobs: boolean; suite_id?: string };
}

export interface DriftPairDiff {
    question_id: string;
    category: string;
    baseline_passed: boolean;
    candidate_passed: boolean;
    baseline_reason?: string;
    candidate_reason?: string;
}

export interface DriftCompareResponse {
    candidate_result_id: number;
    baseline_result_id: number;
    candidate_model: string;
    baseline_model: string;
    candidate_channel: string;
    baseline_channel: string;
    comparison: {
        compatible: boolean;
        incompatibility_reason?: string;
        verdict: string;
        headline: string;
        disclaimer: string;
        paired_count: number;
        candidate_pass_rate: number;
        baseline_pass_rate: number;
        delta_pass_rate: number;
        regressed: number;
        improved: number;
        mcnemar_p?: number;
        entropy_delta?: number;
        top1_prob_delta?: number;
        pairs: DriftPairDiff[] | null;
    };
}

export function useDriftPlan(input: {
    channelId: number;
    model: string;
    repeats: DriftRepeats;
    wantLogprobs: boolean;
    enabled?: boolean;
}) {
    const model = input.model.trim();
    return useQuery({
        queryKey: ['model-audit', 'drift-plan', input.channelId, model, input.repeats, input.wantLogprobs],
        // Never display a quote from the previous channel, model or option set.
        placeholderData: undefined,
        queryFn: ({ signal }) => apiClient.get<DriftPlanResponse>('/api/v1/model-audit/drift-plan', {
            channel_id: input.channelId,
            model,
            repeats: input.repeats,
            want_logprobs: input.wantLogprobs,
        }, { signal }),
        enabled: (input.enabled ?? true) && input.channelId > 0 && model !== '',
        retry: false,
    });
}

export function useEnqueueDriftCheck() {
    const client = useQueryClient();
    return useMutation({
        mutationFn: (input: EnqueueDriftInput) => apiClient.post<{
            job_id: number; result_ids: number[]; kind: 'drift_check'; planned_calls: number;
        }>('/api/v1/model-audit/enqueue', input),
        retry: false,
        onSuccess: () => { void client.invalidateQueries({ queryKey: ['model-audit', 'jobs'] }); },
    });
}

// Offline comparison is explicit: mounting a card or editing the baseline never posts.
export function useDriftCompare() {
    return useMutation({
        mutationFn: (input: { result_id: number; baseline_result_id: number }) =>
            apiClient.post<DriftCompareResponse>('/api/v1/model-audit/drift-compare', input),
        retry: false,
    });
}
