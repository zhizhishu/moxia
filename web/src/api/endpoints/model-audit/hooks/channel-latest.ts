import { useQuery } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { AuditResult } from './jobs';

export type ChannelLatestAudit = AuditResult & {
    chip: 'ok' | 'warn' | 'fail' | 'none';
    chip_label: string;
    headline?: string;
    summary?: string;
    points?: string[];
};

export function useChannelLatestAudits(channelId: number, enabled = true) {
    return useQuery({
        queryKey: ['model-audit', 'channel-latest', channelId],
        queryFn: async () =>
            apiClient.get<ChannelLatestAudit[]>(`/api/v1/model-audit/channels/${channelId}/latest`),
        enabled: enabled && channelId > 0,
        staleTime: 15_000,
    });
}

/* ------------------------------------------------------------------ *
 * hlwy「1–355 单数字」基准对照
 *
 * 与上面的多探针检测是同一张任务表上的另一种 kind，但语义完全不同：
 * 它发同一个题目 N 次（100/200）、只统计数字分布，不参与风险计分。
 * 请求侧只允许三个字段（samples / baseline_id / protocol_id），候选基准由
 * 服务端在入队那一刻固化——客户端能注入候选，就能把相似度刷到自己想要的位置。
 * ------------------------------------------------------------------ */
