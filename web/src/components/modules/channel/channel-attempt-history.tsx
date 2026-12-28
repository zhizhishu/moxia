'use client';

import { useState } from 'react';

interface Attempt {
    log_id: number | string;
    attempt_num: number;
    channel_key_id?: number;
    time: number;
    model_name: string;
    request_model_name?: string;
    success: boolean;
    status: string;
    http_status?: number;
    duration_ms?: number;
}
interface History {
    channel_id: number;
    attempts: Attempt[];
    has_more: boolean;
    truncated: boolean;
}

// Load only after an explicit read. This button never sends a model request.
export function ChannelAttemptHistory({ channelID, keyID }: { channelID: number; keyID: number }) {
    return <HistoryForKey key={channelID + ':' + keyID} channelID={channelID} keyID={keyID} />;
}

function HistoryForKey({ channelID, keyID }: { channelID: number; keyID: number }) {
    const [page, setPage] = useState<History>();
    const [loading, setLoading] = useState(false);
    const [failed, setFailed] = useState(false);
    const read = async () => {
        if (loading) return;
        setLoading(true);
        setFailed(false);
        try {
            const { apiClient } = await import('@/api/client');
            const params = new URLSearchParams({ channel_id: String(channelID), hours: '24', limit: '20' });
            if (keyID) params.set('channel_key_id', String(keyID));
            const result = await apiClient.get<History>('/api/v1/channel/attempts?' + params);
            if (result.channel_id !== channelID || !Array.isArray(result.attempts)) throw Error('invalid history');
            setPage(result);
        } catch {
            setFailed(true);
        } finally {
            setLoading(false);
        }
    };
    return (
        <section className="min-w-0 border-t border-hairline pt-2 text-xs">
            <div className="flex flex-wrap items-center justify-between gap-x-2">
                <h3 className="font-medium">近 24 小时业务尝试 · {keyID ? 'Key #' + keyID : '本渠道全部 Key'}</h3>
                <button type="button" disabled={loading} onClick={read} className="min-h-11 font-medium text-primary">
                    {loading ? '读取中…' : page ? '刷新记录' : '查看记录'}
                </button>
            </div>
            {failed && <p role="alert" className="text-destructive">查询失败，请重试。</p>}
            {page && <>
                <p className="mb-2 leading-5 text-muted-foreground">仅显示本渠道的实际尝试，不含主动测试；其他渠道接手成功不计入本渠道。</p>
                {page.attempts.length === 0 && <p>本次查询范围内没有匹配的业务尝试。</p>}
                <ul className="divide-y divide-hairline">
                    {page.attempts.map((row, i) => <li key={row.log_id + ':' + row.attempt_num + ':' + i}
                        className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-1 py-2 leading-5 tabular-nums sm:grid-cols-[10rem_minmax(0,1fr)_auto]">
                        <time className="text-muted-foreground">{new Date(row.time * 1000).toLocaleString()}</time>
                        <span className="min-w-0 [overflow-wrap:anywhere] max-sm:col-span-2 max-sm:row-start-2">
                            {row.channel_key_id ? 'Key #' + row.channel_key_id + ' · ' : ''}{row.model_name || row.request_model_name || '—'}
                        </span>
                        <span className={row.success ? 'text-primary' : 'text-foreground'}>
                            {row.success ? '成功' : row.status === 'skipped' ? '跳过' : '未成功'}{row.http_status ? ' · ' + row.http_status : ''}
                            {row.duration_ms != null ? ' · ' + row.duration_ms + ' ms' : ''}
                        </span>
                    </li>)}
                </ul>
                {(page.has_more || page.truncated) && <p className="mt-2 text-muted-foreground">查询已达上限，仅展示最近的匹配记录。</p>}
            </>}
        </section>
    );
}
