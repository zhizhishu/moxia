'use client';

import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/api/client';
import { normalizePresetLocale } from './rule-presets';

type Change = { id: number; key: string; admin_id: number; created_at: string; source: string; rule_id?: string };
type Observation = { reviewed: number; hits: number; unaudited: number; truncated: boolean };
type Trend = { seconds: number; before: Observation; after: Observation };
const url = '/api/v1/request-audit/changes';
const copy = {
    zh_hans: { title: '配置变更记录', base: '决策模型', audit: '审查设置', admin: '管理员', show: '查看前后命中', hide: '收起', before: '变更前', after: '变更后', none: '暂无记录', pending: '读取中', error: '无法读取变更记录', hits: '命中 / 已审', other: '未审', limited: '仅列靠近变更的 500 条', window: '前后各', note: '按留存的决策记录统计，命中不等于误判。' },
    zh_hant: { title: '配置變更記錄', base: '決策模型', audit: '審查設定', admin: '管理員', show: '查看前後命中', hide: '收起', before: '變更前', after: '變更後', none: '暫無記錄', pending: '讀取中', error: '無法讀取變更記錄', hits: '命中 / 已審', other: '未審', limited: '僅列靠近變更的 500 筆', window: '前後各', note: '依保留的決策記錄統計，命中不等於誤判。' },
    en: { title: 'Recent changes', base: 'Decision model', audit: 'Review settings', admin: 'Admin', show: 'Compare matches', hide: 'Collapse', before: 'Before', after: 'After', none: 'No records', pending: 'Loading', error: 'Unable to load change history', hits: 'Matches / reviewed', other: 'Unreviewed', limited: 'Nearest 500 records only', window: 'On each side', note: 'Based on retained decision records. A match is not a false positive.' },
};

function TrendView({ change, labels }: { change: number; labels: typeof copy.en }) {
    const { data, isError } = useQuery({
        queryKey: ['audit-changes', change],
        queryFn: ({ signal }) => apiClient.get<Trend>(url, { change_id: change }, { signal }),
        retry: false,
        gcTime: 0,
    });
    if (isError) return <p role="alert">{labels.error}</p>;
    if (!data) return <p role="status">{labels.pending}</p>;
    if (!data.seconds) return <p>{labels.none}</p>;
    const values = (row: Observation) => row.reviewed + row.unaudited === 0 ? labels.none
        : `${labels.hits} ${row.hits} / ${row.reviewed}　${labels.other} ${row.unaudited}`;
    return <div className="space-y-2 pb-4 text-sm tabular-nums">
        <p>{labels.before}　{values(data.before)}</p>
        <p>{labels.after}　{values(data.after)}</p>
        <p className="text-xs text-muted-foreground">{labels.window} {data.seconds}s　{labels.note}</p>
        {(data.before.truncated || data.after.truncated) && <p>{labels.limited}</p>}
    </div>;
}

export function ChangeHistory({ locale }: { locale: string }) {
    const t = copy[normalizePresetLocale(locale)];
    const [open, setOpen] = useState(false);
    const [selected, setSelected] = useState(0);
    const { data, isError } = useQuery({
        queryKey: ['audit-changes', 'recent'],
        queryFn: ({ signal }) => apiClient.get<Change[]>(url, undefined, { signal }),
        enabled: open,
        staleTime: 0,
        gcTime: 0,
        retry: false,
    });
    return <details className="min-w-0 px-4 text-sm" onToggle={event => {
        setOpen(event.currentTarget.open);
        setSelected(0);
    }}>
        <summary className="min-h-11 cursor-pointer py-3 font-medium">{t.title}</summary>
        {open && (isError ? <p role="alert">{t.error}</p> : !data ? <p role="status">{t.pending}</p> : !data.length ? <p>{t.none}</p> : data.map(item => (
            <div key={item.id} className="space-y-2 py-2">
                <div className="flex flex-wrap items-center justify-between gap-x-4">
                    <div className="min-w-0 break-all">
                        {item.key === 'decision_base' ? t.base : t.audit} {item.rule_id}
                        <p className="text-xs text-muted-foreground">{new Date(item.created_at).toLocaleString()}　{t.admin} #{item.admin_id}</p>
                    </div>
                    {item.rule_id && item.source === 'assistant' && <button type="button" aria-expanded={selected === item.id}
                        className="min-h-11 font-medium underline-offset-4 hover:underline" onClick={() => setSelected(selected === item.id ? 0 : item.id)}>
                        {selected === item.id ? t.hide : t.show}
                    </button>}
                </div>
                {selected === item.id && <TrendView change={item.id} labels={t} />}
            </div>
        )))}
    </details>;
}
