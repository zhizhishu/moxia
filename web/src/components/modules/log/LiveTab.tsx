'use client';

// 日志页「实时」标签（fix-ui1127a）：正在进行的请求占满整页，不再是折叠面板。
// 数据与 LiveActivityPanel 同一套（SSE 在途状态 + 救援干预），顶部一排下拉筛选
// （fix-ui1127a-r1 第 2 条：与请求日志同风格的下拉框，选项取当前在途集合里出现过
// 的用户/Key、渠道、模型、端点——文本框让人猜值，下拉直接列实际存在的值）。
// 默认按已耗时倒序（开始最早的在最前），请求结束就从列表移走。

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useRequestStateStream } from '@/api/endpoints/log';
import { useAuthStore } from '@/api/endpoints/user';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { endpointFilterFamily, endpointLabel, endpointFilters } from './log-page-model';
import { LiveActivityPanel } from './LiveActivityPanel';
import { cn } from '@/lib/utils';

function uniq(values: (string | number | undefined)[]): string[] {
    const set = new Set<string>();
    for (const v of values) {
        if (v === undefined || v === null || v === '') continue;
        set.add(String(v));
    }
    return [...set].sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
}

export function LiveTab() {
    const t = useTranslations('log.liveTab');
    // 端点显示名复用请求日志页那一套（log.list.filters.endpointLabels.*）。
    const tLog = useTranslations('log');
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    const { states: requestStates, isConnected: requestStateConnected } = useRequestStateStream(true);

    const [userKeyFilter, setUserKeyFilter] = useState('');
    const [channelFilter, setChannelFilter] = useState('');
    const [modelFilter, setModelFilter] = useState('');
    const [endpointFilter, setEndpointFilter] = useState('');

    const running = useMemo(() => requestStates.filter((state) => state.status === 'running'), [requestStates]);

    // 下拉选项来自当前在途集合：用户/Key 合并为一个下拉（u:/k: 前缀区分），其余各一列。
    const userKeyOptions = useMemo(() => {
        if (!isAdmin) return [];
        const users = uniq(running.map((s) => s.user_id)).map((id) => ({ value: `u:${id}`, label: `${t('userPrefix')} ${id}` }));
        const keys = uniq(running.map((s) => s.api_key_id)).map((id) => ({ value: `k:${id}`, label: `Key ${id}` }));
        return [...users, ...keys];
    }, [isAdmin, running, t]);
    const channelOptions = useMemo(() => uniq(running.map((s) => s.target_channel)), [running]);
    const modelOptions = useMemo(() => uniq(running.flatMap((s) => [s.model, s.target_model])), [running]);
    // 端点选项：认识的族合并成一项（与后端 <family>_<variant> 口径一致），认不出的保留原始
    // 端点本身——不能因为没登记就让人选不到在途请求。机器族名与在途的真实变体都进搜索池。
    const endpointOptions = useMemo<SearchableSelectOption[]>(() => {
        // 规范次序索引：endpointFilters 已经按 core → media → extended → internal 排好，且 internal 在最后。
        const canonicalOrder = new Map(endpointFilters.map((item, index) => [item.value, index]));
        const variants = new Map<string, Set<string>>();
        for (const state of running) {
            const raw = state.endpoint?.trim();
            if (!raw) continue;
            const key = endpointFilterFamily(raw) ?? raw;
            const seen = variants.get(key) ?? new Set<string>();
            seen.add(raw);
            variants.set(key, seen);
        }
        return [...variants.entries()]
            // 顺序跟随 endpointFilters 的规范次序（core → media → extended → internal），不按字母排：
            // 字母序会把 media 排到 core 前、model_test 排到 extended 前。认不出的原始端点追加在后面。
            .sort(([a], [b]) => (canonicalOrder.get(a) ?? Number.MAX_SAFE_INTEGER) - (canonicalOrder.get(b) ?? Number.MAX_SAFE_INTEGER)
                || a.localeCompare(b, undefined, { numeric: true }))
            .map(([key, raws]) => {
                const entry = endpointFilters.find((item) => item.value === key);
                return {
                    value: key,
                    label: endpointLabel(key, tLog),
                    keywords: [...new Set([key, ...raws])].join(' '),
                    // 分组名在 log.list.filters.endpointGroups.* 下，必须用 log 命名空间的 tLog。
                    group: entry?.group ? tLog(`list.filters.endpointGroups.${entry.group}`) : undefined,
                    muted: entry?.group === 'internal' ? true : undefined,
                };
            });
    }, [running, tLog]);

    const filtered = useMemo(() => {
        return running.filter((state) => {
            if (userKeyFilter) {
                const [kind, id] = userKeyFilter.split(':');
                if (kind === 'u' && String(state.user_id ?? '') !== id) return false;
                if (kind === 'k' && String(state.api_key_id ?? '') !== id) return false;
            }
            if (channelFilter && state.target_channel !== channelFilter) return false;
            if (modelFilter && state.model !== modelFilter && state.target_model !== modelFilter) return false;
            // 端点按族筛选（与后端 <family>_<variant> 匹配口径一致）：同族变体合成一项，
            // 认不出的族回落到原始端点，两边都用同一个 key。
            if (endpointFilter && (endpointFilterFamily(state.endpoint) ?? state.endpoint?.trim()) !== endpointFilter) return false;
            return true;
        });
    }, [running, userKeyFilter, channelFilter, modelFilter, endpointFilter]);

    // 默认按已耗时倒序：开始最早（=跑得最久）的排最前。
    const sorted = useMemo(() => {
        return [...filtered].sort((a, b) => {
            const ta = new Date(a.started_at).getTime();
            const tb = new Date(b.started_at).getTime();
            return ta - tb;
        });
    }, [filtered]);

    const triggerClass = 'max-sm:min-h-11 min-w-0 flex-1 text-xs sm:flex-none sm:w-36';

    return (
        <div className="flex min-h-0 flex-1 flex-col gap-3">
            <div className="flex flex-none flex-wrap items-center gap-2 rounded-2xl border border-border bg-card p-3 shadow-sm sm:px-4">
                {isAdmin && (
                    <SearchableSelect
                        ariaLabel={t('filterUserKey')}
                        value={userKeyFilter}
                        onValueChange={setUserKeyFilter}
                        options={[{ value: '', label: t('filterUserKey') }, ...userKeyOptions]}
                        placeholder={t('filterUserKey')}
                        className={triggerClass}
                    />
                )}
                <SearchableSelect
                    ariaLabel={t('filterChannel')}
                    value={channelFilter}
                    onValueChange={setChannelFilter}
                    options={[{ value: '', label: t('filterChannel') }, ...channelOptions.map((value) => ({ value, label: value }))]}
                    placeholder={t('filterChannel')}
                    className={triggerClass}
                />
                <SearchableSelect
                    ariaLabel={t('filterModel')}
                    value={modelFilter}
                    onValueChange={setModelFilter}
                    options={[{ value: '', label: t('filterModel') }, ...modelOptions.map((value) => ({ value, label: value }))]}
                    placeholder={t('filterModel')}
                    className={triggerClass}
                />
                <SearchableSelect
                    ariaLabel={t('filterEndpoint')}
                    value={endpointFilter}
                    onValueChange={setEndpointFilter}
                    options={[{ value: '', label: t('filterEndpoint') }, ...endpointOptions]}
                    placeholder={t('filterEndpoint')}
                    className={triggerClass}
                />
                <span className={cn('text-xs tabular-nums text-muted-foreground')}>
                    {t('inFlight', { count: sorted.length })}
                </span>
            </div>
            <div className="min-h-0 flex-1">
                <LiveActivityPanel
                    isAdmin={isAdmin}
                    enabled
                    fullPage
                    requestStates={sorted}
                    requestStateConnected={requestStateConnected}
                    historyLogIDs={new Set()}
                />
            </div>
        </div>
    );
}
