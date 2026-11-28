'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import type { APIKey } from '@/api/endpoints/apikey';
import { Switch } from '@/components/ui/switch';
import { useRelTime } from '@/components/modules/user/components/shared';
import { Checkbox, Pill } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';

// 「哪些 Key 开了审查」表（稿 05 第 ④ 块）：勾选 + 开关 + 阈值覆盖，批量开关在卡片标题行。
// 写的是 api key 自己的 request_audit / request_audit_threshold 两个字段（后端早就有），
// 阈值空着 = 用规则默认（后端 0 = 不覆盖）。
// 「近 7 天审查 / 命中」两列要按 api_key_id 聚合拦截记录，后端还没有那个查询接口，
// 所以先显示「—」并挂一句说明，不编数字。

const inputCls = 'h-8 w-20 rounded-lg border border-input bg-background px-2 text-right text-xs tabular-nums outline-none focus-visible:ring-2 focus-visible:ring-ring';

/** 阈值覆盖：本地输入，失焦才提交；空 = 用规则默认。 */
function ThresholdCell({ apiKey, disabled, onCommit }: { apiKey: APIKey; disabled: boolean; onCommit: (threshold: number) => void }) {
    const t = useTranslations('riskAudit.keys');
    const server = apiKey.request_audit_threshold && apiKey.request_audit_threshold > 0 ? String(apiKey.request_audit_threshold) : '';
    const [text, setText] = useState(server);
    const [seenServer, setSeenServer] = useState(server);
    if (server !== seenServer) {
        setSeenServer(server);
        setText(server);
    }
    const commit = () => {
        const raw = text.trim();
        const next = raw === '' ? 0 : Number(raw);
        // 口径同后端：0 或空 = 不覆盖；给的是 (0,1] 才收，其它原样退回已保存值。
        if (!Number.isFinite(next) || next < 0 || next > 1) {
            setText(server);
            return;
        }
        if (next === (apiKey.request_audit_threshold ?? 0)) return;
        onCommit(next);
    };
    return (
        <input
            value={text}
            onChange={(event) => setText(event.target.value)}
            onBlur={commit}
            onKeyDown={(event) => { if (event.key === 'Enter') event.currentTarget.blur(); }}
            placeholder={t('useDefault')}
            aria-label={t('threshold')}
            title={t('thresholdHint')}
            inputMode="decimal"
            disabled={disabled || !apiKey.request_audit}
            className={cn(inputCls, 'placeholder:text-[10px] placeholder:text-muted-foreground disabled:opacity-50')}
        />
    );
}

export function KeyAuditTable({ keys, selected, onSelect, onSelectPage, onAudit, onThreshold, pendingKeyId }: {
    keys: APIKey[];
    selected: Set<number>;
    onSelect: (id: number, on: boolean) => void;
    onSelectPage: (on: boolean) => void;
    onAudit: (apiKey: APIKey, enabled: boolean) => void;
    onThreshold: (apiKey: APIKey, threshold: number) => void;
    pendingKeyId: number | null;
}) {
    const t = useTranslations('riskAudit.keys');
    const rel = useRelTime();
    const [nowSec] = useState(() => Math.floor(Date.now() / 1000));
    const allSelected = keys.length > 0 && keys.every((apiKey) => selected.has(apiKey.id));

    return (
        <div className="w-full overflow-x-auto">
            <table className="w-full min-w-[46rem] text-sm">
                <thead>
                    <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                        <th className="w-[44px] py-2 pl-4 pr-0 sm:pl-5">
                            <Checkbox
                                checked={allSelected}
                                indeterminate={!allSelected && keys.some((apiKey) => selected.has(apiKey.id))}
                                onChange={onSelectPage}
                                label={t('selectAll')}
                            />
                        </th>
                        <th className="px-2 py-2 font-medium">{t('key')}</th>
                        <th className="w-[116px] px-2 py-2 font-medium">{t('owner')}</th>
                        <th className="w-[80px] px-2 py-2 font-medium">{t('audit')}</th>
                        <th className="w-[132px] px-2 py-2 font-medium">{t('threshold')}</th>
                        <th className="w-[112px] px-2 py-2 text-right font-medium">{t('hits7d')}</th>
                        <th className="w-[92px] py-2 pl-2 pr-4 text-right font-medium sm:pr-5">{t('hitCount')}</th>
                    </tr>
                </thead>
                <tbody>
                    {keys.length === 0 ? (
                        <tr>
                            <td colSpan={7} className="px-4 py-10 text-center text-sm text-muted-foreground sm:px-5">{t('empty')}</td>
                        </tr>
                    ) : keys.map((apiKey) => {
                        const on = apiKey.request_audit === true;
                        return (
                            <tr key={apiKey.id} className={cn('border-b border-border/50 last:border-b-0', selected.has(apiKey.id) && 'bg-primary/5')}>
                                <td className="py-2.5 pl-4 pr-0 sm:pl-5">
                                    <Checkbox
                                        checked={selected.has(apiKey.id)}
                                        onChange={(next) => onSelect(apiKey.id, next)}
                                        label={t('selectOne', { name: apiKey.name })}
                                    />
                                </td>
                                <td className="max-w-0 px-2 py-2.5">
                                    <div className="truncate text-sm font-medium">{apiKey.name}</div>
                                    <div className="truncate text-[11px] text-muted-foreground">
                                        #{apiKey.id}
                                        {' · '}
                                        {apiKey.last_used_at ? t('lastUsed', { when: rel(apiKey.last_used_at, nowSec) }) : t('neverUsed')}
                                    </div>
                                </td>
                                <td className="truncate px-2 py-2.5 text-xs">{apiKey.user_name || (apiKey.user_id ? `#${apiKey.user_id}` : '—')}</td>
                                <td className="px-2 py-2.5">
                                    <Switch
                                        checked={on}
                                        disabled={pendingKeyId === apiKey.id}
                                        onCheckedChange={(next) => onAudit(apiKey, next)}
                                        aria-label={`${on ? t('turnOff') : t('turnOn')} ${apiKey.name}`}
                                    />
                                </td>
                                <td className="px-2 py-2.5">
                                    <ThresholdCell apiKey={apiKey} disabled={pendingKeyId === apiKey.id} onCommit={(threshold) => onThreshold(apiKey, threshold)} />
                                </td>
                                <td className="px-2 py-2.5 text-right text-xs text-muted-foreground" title={t('hitsUnavailable')}>—</td>
                                <td className="py-2.5 pl-2 pr-4 text-right text-xs text-muted-foreground sm:pr-5" title={t('hitsUnavailable')}>—</td>
                            </tr>
                        );
                    })}
                </tbody>
            </table>
        </div>
    );
}

/** 卡片底部那句：多少把 Key、多少把开着审查。 */
export function KeyAuditSummary({ keys }: { keys: APIKey[] }) {
    const t = useTranslations('riskAudit.keys');
    const on = keys.filter((apiKey) => apiKey.request_audit).length;
    return (
        <span className="flex flex-wrap items-center gap-2">
            <span>{t('summary', { total: keys.length, on })}</span>
            <Pill tone="outline" className="font-normal text-muted-foreground">{t('summaryHint')}</Pill>
        </span>
    );
}
