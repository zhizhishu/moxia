'use client';

// 日志页「实时」标签（fix-ui1127a）：正在进行的请求占满整页，不再是折叠面板。
// 数据与 LiveActivityPanel 同一套（SSE 在途状态 + 救援干预）。顶部是响应式栅格里的
// 可搜索下拉筛选（fix-ui1127a-r1 第 2 条：与请求日志同风格，选项取当前在途集合里出现过
// 的用户/Key、渠道、模型、端点——文本框让人猜值，下拉直接列实际存在的值）。
// 默认按已耗时倒序（开始最早的在最前），请求结束就从列表移走。
//
// Track13：筛选排手机 2 栏 / md 4 栏 / lg 共 12 栏（管理员每格 3 栏、普通用户 3 个下拉各 4 栏铺满）；
// 高度链上任何一层不是 flex 容器，面板的 flex-1 就会失效、高度退化成内容高度（详见宿主处注释）。

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { useRequestStateStream } from '@/api/endpoints/log';
import { useAuthStore } from '@/api/endpoints/user';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { endpointFilterFamily, endpointLabel, endpointFilters } from './log-page-model';
import { LiveActivityPanel } from './LiveActivityPanel';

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
    // 端点显示名复用请求日志页那一套（log.list.filters.endpointLabels.*），
    // 「全部渠道」也只有语言包里已有的那份（toolbar.popover.filter.channel.all）——
    // 这份修复不加键、不改语言包，「全部用户/模型/端点」同理走已有的 all 文案。
    const tLog = useTranslations('log');
    const tToolbar = useTranslations('toolbar.popover.filter');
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

    // 下拉触发器：手机 44px 高、桌面 36px，宽度撑满所在栅格列。管理员 4 个下拉各占 3 栏铺满 12 栏；
    // 普通用户只有 3 个下拉、各占 4 栏，同样铺满。长文案由 SearchableSelect 自己 truncate 收住。
    const triggerClass = 'min-h-11 w-full min-w-0 max-w-full text-xs md:min-h-9 lg:col-span-3';
    const triggerClassUser = 'min-h-11 w-full min-w-0 max-w-full text-xs md:min-h-9 lg:col-span-4';
    const triggerClassForViewer = isAdmin ? triggerClass : triggerClassUser;

    return (
        // 根只裁横向（overflow-x-clip），纵向保持 visible，不新增第二个纵向滚动主。
        <div className="flex min-h-0 min-w-0 max-w-full flex-1 flex-col gap-3 overflow-x-clip">
            <div className="grid min-w-0 grid-cols-2 gap-2 md:grid-cols-4 lg:grid-cols-12 flex-none max-w-full rounded-2xl border border-border/60 bg-card/80 p-3 sm:px-4">
                {/* 用户/Key 合并成一个下拉：ariaLabel 保留「用户/Key」语义，默认项用已有的「全部用户」。 */}
                {isAdmin && (
                    <SearchableSelect
                        ariaLabel={t('filterUserKey')}
                        value={userKeyFilter}
                        onValueChange={setUserKeyFilter}
                        options={[{ value: '', label: tLog('mediaTasks.userAll') }, ...userKeyOptions]}
                        placeholder={tLog('mediaTasks.userAll')}
                        className={triggerClass}
                    />
                )}
                <SearchableSelect
                    ariaLabel={t('filterChannel')}
                    value={channelFilter}
                    onValueChange={setChannelFilter}
                    options={[{ value: '', label: tToolbar('channel.all') }, ...channelOptions.map((value) => ({ value, label: value }))]}
                    placeholder={tToolbar('channel.all')}
                    className={triggerClassForViewer}
                />
                <SearchableSelect
                    ariaLabel={t('filterModel')}
                    value={modelFilter}
                    onValueChange={setModelFilter}
                    options={[{ value: '', label: tLog('list.filters.allModels') }, ...modelOptions.map((value) => ({ value, label: value }))]}
                    placeholder={tLog('list.filters.allModels')}
                    className={triggerClassForViewer}
                />
                <SearchableSelect
                    ariaLabel={t('filterEndpoint')}
                    value={endpointFilter}
                    onValueChange={setEndpointFilter}
                    options={[{ value: '', label: tLog('list.filters.allEndpoints') }, ...endpointOptions]}
                    placeholder={tLog('list.filters.allEndpoints')}
                    className={triggerClassForViewer}
                />
            </div>
            {/* 在途计数独立成行：塞进 2/4/12 栏的筛选栅格会把某一列挤成只剩数字。 */}
            <div className="flex items-center justify-between gap-2 flex-none min-w-0 max-w-full px-1">
                <span className="min-w-0 truncate text-xs tabular-nums text-muted-foreground">
                    {t('inFlight', { count: sorted.length })}
                </span>
            </div>
            {/* 面板宿主必须是 flex 列：否则面板的 flex-1 失效，滚动区拿到内容高度，手机上滚不动。 */}
            <div className="flex min-h-0 min-w-0 max-w-full flex-1 flex-col">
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
