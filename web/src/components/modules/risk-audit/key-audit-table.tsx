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
// 手机（<768px）照用户页移动列表叠排：勾选 + 名称 / 所有者 + 上次使用 / 开关 + 阈值 / 统计在末尾。

const inputCls = 'h-8 w-20 rounded-lg border border-input bg-background px-2 text-right text-xs tabular-nums outline-none focus-visible:ring-2 focus-visible:ring-ring max-sm:h-11';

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

/** 所有者：对不上用户名就按用户 id 显示，不编名字。 */
function ownerLabel(apiKey: APIKey): string {
    return apiKey.user_name || (apiKey.user_id ? `#${apiKey.user_id}` : '—');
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

    if (keys.length === 0) {
        return <div className="px-3 py-12 text-center text-sm text-muted-foreground">{t('empty')}</div>;
    }

    return (
        <>
            {/* 桌面：通栏表 */}
            <div className="hidden w-full overflow-x-auto md:block">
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
                        {keys.map((apiKey) => {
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
                                    <td className={cn(td, 'truncate text-xs')}>{ownerLabel(apiKey)}</td>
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

            {/* 手机：一把 Key 一张卡（勾选 + 名称 / 所有者 + 上次使用 / 开关 + 阈值 / 统计在末尾） */}
            <div className="p-3 md:hidden">
                <div className="mb-2 flex items-center gap-2 text-xs text-muted-foreground">
                    <Checkbox
                        checked={allSelected}
                        indeterminate={!allSelected && keys.some((apiKey) => selected.has(apiKey.id))}
                        onChange={onSelectPage}
                        label={t('selectAll')}
                    />
                    {t('selectAll')}
                </div>
                <div className="space-y-2.5">
                    {keys.map((apiKey) => {
                        const on = apiKey.request_audit === true;
                        return (
                            <div
                                key={apiKey.id}
                                data-audit-key-card={apiKey.id}
                                className={cn('rounded-2xl border border-border px-3 py-2.5', selected.has(apiKey.id) && 'border-primary/40 bg-primary/5')}
                            >
                                <div className="flex min-w-0 items-center gap-2">
                                    <Checkbox
                                        checked={selected.has(apiKey.id)}
                                        onChange={(next) => onSelect(apiKey.id, next)}
                                        label={t('selectOne', { name: apiKey.name })}
                                    />
                                    <span className="min-w-0 flex-1 truncate text-sm font-medium">{apiKey.name}</span>
                                    <span className="shrink-0 text-[11px] text-muted-foreground tabular-nums">#{apiKey.id}</span>
                                </div>
                                <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
                                    <span className="min-w-0 truncate">{t('owner')} {ownerLabel(apiKey)}</span>
                                    <span aria-hidden>·</span>
                                    <span className="shrink-0">
                                        {apiKey.last_used_at ? t('lastUsed', { when: rel(apiKey.last_used_at, nowSec) }) : t('neverUsed')}
                                    </span>
                                </div>
                                <div className="mt-1.5 flex flex-wrap items-center gap-2">
                                    <label className="flex min-h-11 items-center">
                                        <Switch
                                            checked={on}
                                            disabled={pendingKeyId === apiKey.id}
                                            onCheckedChange={(next) => onAudit(apiKey, next)}
                                            aria-label={`${on ? t('turnOff') : t('turnOn')} ${apiKey.name}`}
                                        />
                                    </label>
                                    <span className="text-xs text-muted-foreground">{t('threshold')}</span>
                                    <ThresholdCell apiKey={apiKey} disabled={pendingKeyId === apiKey.id} onCommit={(threshold) => onThreshold(apiKey, threshold)} />
                                </div>
                                <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-muted-foreground">
                                    <span className="tabular-nums" title={t('hitsUnavailable')}>{t('hits7d')} —</span>
                                    <span aria-hidden>·</span>
                                    <span className="tabular-nums" title={t('hitsUnavailable')}>{t('hitCount')} —</span>
                                </div>
                            </div>
                        );
                    })}
                </div>
            </div>
        </>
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
