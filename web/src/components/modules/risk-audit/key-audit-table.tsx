'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import type { APIKey } from '@/api/endpoints/apikey';
import { Switch } from '@/components/ui/switch';
import { useRelTime } from '@/components/modules/user/components/shared';
import { Checkbox, Pill } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';

// 「哪些 Key 开了审查」表（稿 05）：勾选 + 开关 + 阈值覆盖，批量开关在卡片顶行。
// 写的是 api key 自己的 request_audit / request_audit_threshold 两个字段（后端早就有），
// 阈值空着 = 用规则默认（后端 0 = 不覆盖）。
// 「近 7 天审查 / 命中」两列要按 api_key_id 聚合拦截记录，后端还没有那个查询接口，
// 所以先显示「—」并挂一句说明，不编数字。
// 表格密度和用户页那张表一致：表头 40 高、单元格 px-3 py-3、行分隔线 border-border/70。

const inputCls = 'h-8 w-20 rounded-lg border border-input bg-background px-2 text-right text-xs tabular-nums outline-none focus-visible:ring-2 focus-visible:ring-ring';

const th = 'h-10 px-3 text-left align-middle text-xs font-medium whitespace-nowrap text-muted-foreground';
const td = 'px-3 py-3 align-middle';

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
                    <tr className="border-b border-border/70">
                        <th className={cn(th, 'w-[44px] pr-0')}>
                            <Checkbox
                                checked={allSelected}
                                indeterminate={!allSelected && keys.some((apiKey) => selected.has(apiKey.id))}
                                onChange={onSelectPage}
                                label={t('selectAll')}
                            />
                        </th>
                        <th className={th}>{t('key')}</th>
                        <th className={cn(th, 'w-[116px]')}>{t('owner')}</th>
                        <th className={cn(th, 'w-[80px]')}>{t('audit')}</th>
                        <th className={cn(th, 'w-[132px]')}>{t('threshold')}</th>
                        <th className={cn(th, 'w-[112px] text-right')}>{t('hits7d')}</th>
                        <th className={cn(th, 'w-[92px] text-right')}>{t('hitCount')}</th>
                    </tr>
                </thead>
                <tbody>
                    {keys.length === 0 ? (
                        <tr>
                            <td colSpan={7} className="px-3 py-12 text-center text-sm text-muted-foreground">{t('empty')}</td>
                        </tr>
                    ) : keys.map((apiKey) => {
                        const on = apiKey.request_audit === true;
                        return (
                            <tr key={apiKey.id} className={cn('border-b border-border/70 transition-colors last:border-b-0 hover:bg-muted/30', selected.has(apiKey.id) && 'bg-primary/5')}>
                                <td className={cn(td, 'w-[44px] pr-0')}>
                                    <Checkbox
                                        checked={selected.has(apiKey.id)}
                                        onChange={(next) => onSelect(apiKey.id, next)}
                                        label={t('selectOne', { name: apiKey.name })}
                                    />
                                </td>
                                <td className={cn(td, 'max-w-0')}>
                                    <div className="truncate text-sm font-medium">{apiKey.name}</div>
                                    <div className="truncate text-[11px] text-muted-foreground">
                                        #{apiKey.id}
                                        {' · '}
                                        {apiKey.last_used_at ? t('lastUsed', { when: rel(apiKey.last_used_at, nowSec) }) : t('neverUsed')}
                                    </div>
                                </td>
                                <td className={cn(td, 'truncate text-xs')}>{apiKey.user_name || (apiKey.user_id ? `#${apiKey.user_id}` : '—')}</td>
                                <td className={td}>
                                    <Switch
                                        checked={on}
                                        disabled={pendingKeyId === apiKey.id}
                                        onCheckedChange={(next) => onAudit(apiKey, next)}
                                        aria-label={`${on ? t('turnOff') : t('turnOn')} ${apiKey.name}`}
                                    />
                                </td>
                                <td className={td}>
                                    <ThresholdCell apiKey={apiKey} disabled={pendingKeyId === apiKey.id} onCommit={(threshold) => onThreshold(apiKey, threshold)} />
                                </td>
                                <td className={cn(td, 'text-right text-xs text-muted-foreground')} title={t('hitsUnavailable')}>—</td>
                                <td className={cn(td, 'text-right text-xs text-muted-foreground')} title={t('hitsUnavailable')}>—</td>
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
