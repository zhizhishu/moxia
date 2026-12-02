'use client';

import { useMemo } from 'react';
import { AlertCircle, CheckCircle2, XCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { getRelayLogSeverity, type RelayLog } from '@/api/endpoints/log';
import { getModelIcon } from '@/lib/model-icons';
import {
    getLogVerdict, humanizeClient, humanizeErrorCode, humanizeUsageSource,
    humanizeUsageReason, humanizeEndpoint, isModelTestEndpoint,
} from '../humanize';
import { logOutputIncomplete } from '../output-incomplete';
import { formatEndpointName } from './format';

export type CardTranslations = ReturnType<typeof useTranslations>;

/** Shared derived values only: this hook never fetches log details. */
export function useLogPresentation(log: RelayLog, t: CardTranslations, isCircuitProbe: boolean, probeMarker: string) {
    const modelNameToDisplay = log.actual_model_name?.trim() || log.request_model_name?.trim() || '';
    const { Avatar: ModelAvatar, color: brandColor } = useMemo(
        () => getModelIcon(modelNameToDisplay), [modelNameToDisplay]
    );
    const requestAPIKeyName = useMemo(() => log.request_api_key_name?.trim() ?? '', [log.request_api_key_name]);
    const userName = useMemo(() => log.user_name?.trim() ?? '', [log.user_name]);
    const reasoningEffort = useMemo(() => log.reasoning_effort?.trim() ?? '', [log.reasoning_effort]);
    const channelKeyRemark = useMemo(() => log.channel_key_remark?.trim() ?? '', [log.channel_key_remark]);
    const clientLabel = useMemo(() => humanizeClient(log.request_user_agent), [log.request_user_agent]);
    const requestEndpoint = useMemo(() => log.request_endpoint?.trim() ?? '', [log.request_endpoint]);
    const requestPath = useMemo(() => log.request_path?.trim() ?? '', [log.request_path]);
    const isModelTest = isModelTestEndpoint(requestEndpoint) || isModelTestEndpoint(requestPath);
    const requestEndpointLabel = useMemo(
        () => isCircuitProbe ? probeMarker : humanizeEndpoint(formatEndpointName(requestEndpoint || requestPath)) ?? '',
        [isCircuitProbe, probeMarker, requestEndpoint, requestPath]
    );
    const endpointLines = useMemo(() => {
        const lines: Array<{ label: string; value: string }> = [];
        if (isCircuitProbe) lines.push({ label: '接口类型', value: probeMarker });
        else if (requestEndpoint) lines.push({ label: '接口类型', value: humanizeEndpoint(requestEndpoint) ?? requestEndpoint });
        if (requestPath && requestPath !== requestEndpoint) lines.push({ label: '请求路径', value: requestPath });
        if (!lines.length && requestEndpointLabel) lines.push({ label: '接口类型', value: requestEndpointLabel });
        return lines;
    }, [isCircuitProbe, probeMarker, requestEndpoint, requestEndpointLabel, requestPath]);
    const endpointTitle = endpointLines.map((line) => `${line.label}：${line.value}`).join('\n') || requestEndpointLabel;
    const attempts = useMemo(() => log.attempts ?? [], [log.attempts]);
    const upstreamPaths = useMemo(() => {
        const seen = new Set<string>();
        return attempts.map((attempt) => attempt.upstream_path?.trim() ?? '').filter((path) => {
            if (!path || seen.has(path)) return false;
            seen.add(path);
            return true;
        });
    }, [attempts]);
    const upstreamPathTitle = upstreamPaths.length ? `上游路径：\n${upstreamPaths.join('\n')}` : '';
    const errorCode = log.error_code?.trim() ?? '';
    const errorStrategy = log.error_strategy?.trim() ?? '';
    const severity = getRelayLogSeverity(log);
    const hasError = severity === 'error';
    const hasPartialFailure = severity === 'warn';
    const hasMultipleAttempts = attempts.length > 1;
    const shouldShowAttempts = attempts.length > 0 && (hasError || hasPartialFailure || hasMultipleAttempts);
    const attemptCount = log.total_attempts || attempts.length || 1;
    const outputIncomplete = logOutputIncomplete(log);
    const usageSource = log.usage_source?.trim() ?? '';
    const usageMissingReason = log.usage_missing_reason?.trim() ?? '';
    const sessionSource = log.session_source?.trim() ?? '';
    const sessionKey = log.session_key?.trim() ?? '';
    const verdict = getLogVerdict(log, severity);
    const humanErrorCode = humanizeErrorCode(errorCode);
    const humanUsageSource = humanizeUsageSource(usageSource);
    const humanUsageReason = humanizeUsageReason(usageMissingReason);
    const techMeta = [
        log.error_status !== undefined && log.error_status !== null && log.error_status !== 0
            ? { label: 'error_status', value: String(log.error_status) } : null,
        errorCode ? { label: 'error_code', value: errorCode } : null,
        errorStrategy ? { label: 'error_strategy', value: errorStrategy } : null,
        sessionSource ? { label: 'session_source', value: sessionSource } : null,
        sessionKey ? { label: 'session_key', value: sessionKey } : null,
        usageSource ? { label: 'usage_source', value: usageSource } : null,
        usageMissingReason ? { label: 'usage_reason', value: usageMissingReason } : null,
    ].filter((item): item is { label: string; value: string } => item !== null);
    const statusLabel = hasError ? t('failedStatus') : hasPartialFailure ? t('warnStatus') : t('successStatus');
    const StatusIcon = hasError ? XCircle : hasPartialFailure ? AlertCircle : CheckCircle2;
    const statusToneClass = hasError ? 'bg-destructive/10 text-destructive'
        : hasPartialFailure ? 'bg-amber-500/10 text-amber-700 dark:text-amber-300'
            : 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400';
    const statusTextClass = hasError ? 'text-destructive'
        : hasPartialFailure ? 'text-amber-700 dark:text-amber-300' : 'text-emerald-600 dark:text-emerald-400';
    return {
        modelNameToDisplay, ModelAvatar, brandColor, requestAPIKeyName, userName, reasoningEffort,
        channelKeyRemark, clientLabel, requestEndpoint, isModelTest, requestEndpointLabel, endpointLines,
        endpointTitle, attempts, upstreamPaths, upstreamPathTitle, hasError, hasPartialFailure,
        hasMultipleAttempts, shouldShowAttempts, attemptCount, outputIncomplete, verdict,
        humanErrorCode, humanUsageSource, humanUsageReason, techMeta, statusLabel, StatusIcon,
        statusToneClass, statusTextClass,
    };
}

export type LogPresentation = ReturnType<typeof useLogPresentation>;
