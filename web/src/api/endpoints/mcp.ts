import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { apiClient } from '../client';
import type { RelayLog } from './log';

export interface MCPUsage {
    calls: number;
    images: number;
    cost: number;
    failed: number;
}

export interface MCPToolUsage extends MCPUsage {
    tool: string;
}

export interface MCPKeyUsage extends MCPUsage {
    api_key_id: number;
    name: string;
    last_used_at: number;
    last_client: string;
}

export interface MCPUserUsage extends MCPUsage {
    user_id: number;
    name: string;
    last_used_at: number;
    last_api_key_id: number;
    last_api_key_name: string;
    last_client: string;
    tools: MCPToolUsage[];
}

export interface MCPChannelUsage extends MCPUsage {
    channel_id: number;
    name: string;
}

export interface MCPFailureGroup {
    tool: string;
    error: string;
    count: number;
    last_at: number;
    sample_log_id: number;
}

export interface MCPStats {
    totals: MCPUsage;
    prev_totals: MCPUsage;
    bucket: 'hour' | 'day';
    starts: number[];
    series: number[];
    failed_series: number[];
    top_keys: MCPKeyUsage[];
    top_users: MCPUserUsage[];
    top_channels: MCPChannelUsage[];
    failures: MCPFailureGroup[];
    recent: RelayLog[];
}

export const MCP_RANGES = [1, 7, 30] as const;
export type MCPRange = typeof MCP_RANGES[number];

export function useMCPStats(userId?: number, days: MCPRange = 7, viewerScope?: string) {
    return useQuery({
        queryKey: ['mcp', 'stats', userId, days, viewerScope],
        placeholderData: keepPreviousData,
        queryFn: () => apiClient.get<MCPStats>(`/api/v1/mcp/stats?days=${days}`),
        enabled: !!userId,
        refetchInterval: 15000,
    });
}
