'use client';

// 日志页筛选条：端点 / 厂商 / 模型三个可搜索下拉 +（管理员）上游回显选择。
// 从 log-request-page.tsx 抽出来（UI13）：手机筛选弹层里是 2 列网格，桌面 md:contents
// 直接落进筛选行那一排 flex，所以控件本身的宽度契约（手机满格 / 桌面 8.5rem）统一由
// 这里负责，页面只决定摆在哪。状态仍然全在 useLogPageState/useLogPageControls。

import { useMemo } from 'react';
import { useTranslations } from 'next-intl';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { LogHistoryIDPicker } from './log-history-id-picker';
import { endpointFilters, providerFilters } from './log-page-model';

/** 与 state 侧同一个翻译函数类型（next-intl useTranslations('log') 的返回值）。 */
type LogTranslator = ReturnType<typeof useTranslations<'log'>>;

export type LogFilterBarState = {
    t: LogTranslator;
    isAdmin: boolean;
    users: { id: number; username: string }[];
    apiKeysForSelectedUser: { id: number; name: string }[];
    selectedUserID?: number;
    selectedAPIKeyID?: number;
    setSelectedUserID: (id?: number) => void;
    setSelectedAPIKeyID: (id?: number) => void;
    requestSource?: 'mcp';
    setRequestSource: (value?: 'mcp') => void;
    selectedEndpoint: string;
    selectedProvider: string;
    selectedModel: string;
    retriedOnly: boolean;
    setRetriedOnly: (value: boolean) => void;
    mismatchFilter: 'all' | 'mismatch' | 'match';
    setMismatchFilter: (value: 'all' | 'mismatch' | 'match') => void;
    setCurrentPage: (page: number) => void;
    /** 模型候选（state 侧按 facets 远程搜索后给的全集；已自带 '' = 全部模型，这里原样交给 SearchableSelect）。 */
    availableModelOptions: SearchableSelectOption[];
    /** 模型下拉开合回调（state 用它决定何时按当前搜索词查 facets）。 */
    setModelPickerOpen: (open: boolean) => void;
    modelSearchQuery: string;
    setModelSearchQuery: (query: string) => void;
    modelFacetsLoading: boolean;
    modelFacetsFooterHint?: string;
    handleSelectEndpoint: (value: string) => void;
    handleSelectProvider: (value: string) => void;
    handleSelectModel: (value: string) => void;
};

// 手机弹层 2 列（每个控件满格）；44px 触控底线显式写在每个 trigger 上，不靠控件内部默认值。
// 桌面 md:contents 后每个控件固定 8.5rem，不挤压搜索框的最小宽度。
const triggerClass = 'h-11 min-h-11 w-full min-w-0 rounded-lg border-input bg-background px-3 shadow-none md:h-9 md:min-h-9 md:gap-1 md:px-3 dark:bg-background';

const echoFilterModes = [
    { value: 'all', labelKey: 'list.filters.echoAll' },
    { value: 'mismatch', labelKey: 'list.filters.mismatch' },
    { value: 'match', labelKey: 'list.filters.match' },
] as const;

export type LogFilterBarGroup = 'all' | 'primary' | 'advanced';

export function LogFilterBar({ state, group = 'all' }: { state: LogFilterBarState; group?: LogFilterBarGroup }) {
    const {
        t,
        isAdmin,
        requestSource, setRequestSource,
        selectedEndpoint,
        selectedProvider,
        selectedModel,
        retriedOnly,
        setRetriedOnly,
        mismatchFilter,
        setMismatchFilter,
        setCurrentPage,
        availableModelOptions,
        setModelPickerOpen,
        modelSearchQuery,
        setModelSearchQuery,
        modelFacetsLoading,
        modelFacetsFooterHint,
        handleSelectEndpoint,
        handleSelectProvider,
        handleSelectModel,
    } = state;

    const endpointOptions = useMemo<SearchableSelectOption[]>(
        () => endpointFilters.map((entry) => ({
            value: entry.value,
            label: t(entry.labelKey),
            // 原始族名一起进搜索池：能按 "model_test_chat" 这类落库值直接摸到。
            keywords: entry.value,
            group: entry.group ? t(`list.filters.endpointGroups.${entry.group}`) : undefined,
            // 内部连通性测试沉底、视觉上也弱化，免得跟真实业务端点争注意力。
            muted: entry.group === 'internal' ? true : undefined,
        })),
        [t]
    );

    const providerOptions = useMemo<SearchableSelectOption[]>(
        () => providerFilters.map((provider) => ({
            value: provider.value,
            // 厂商名是品牌英文（不翻译）；空值那项是「全部厂商」，必须走语言包。
            label: provider.value ? provider.label : t('list.filters.allProviders'),
            keywords: provider.value,
        })),
        [t]
    );

    const showPrimary = group === 'all' || group === 'primary';
    const showAdvanced = group === 'all' || group === 'advanced';
    const defaultEcho = echoFilterModes[0].value;
    const quickCapsules = [
        {
            key: 'mcp',
            label: t('list.filters.sourceMcp'),
            active: requestSource === 'mcp',
            onToggle: () => {
                setRequestSource(requestSource === 'mcp' ? undefined : 'mcp');
                setCurrentPage(1);
            },
        },
        ...(isAdmin ? [
            {
                key: 'retried',
                label: t('list.filters.retriedOnly'),
                active: retriedOnly,
                onToggle: () => {
                    setRetriedOnly(!retriedOnly);
                    setCurrentPage(1);
                },
            },
            ...echoFilterModes.slice(1).map((mode) => ({
                key: `echo-${mode.value}`,
                label: t(mode.labelKey),
                active: mismatchFilter === mode.value,
                onToggle: () => {
                    setMismatchFilter(mismatchFilter === mode.value ? defaultEcho : mode.value);
                    setCurrentPage(1);
                },
            })),
        ] : []),
    ];

    return (
        <div className="grid min-w-0 grid-cols-2 gap-2 md:contents">
            {showPrimary && isAdmin && <>
                <LogHistoryIDPicker label={t('list.filters.userHistory')} hint={t('list.filters.nameOrID')}
                    choices={state.users.map(({ id, username }) => ({ id, name: username }))}
                    value={state.selectedUserID} className={triggerClass}
                    onChange={(id) => { state.setSelectedUserID(id); setCurrentPage(1); }} />
                <LogHistoryIDPicker label={t('list.filters.keyHistory')} hint={t('list.filters.nameOrID')}
                    choices={state.apiKeysForSelectedUser} value={state.selectedAPIKeyID} className={triggerClass}
                    onChange={(id) => { state.setSelectedAPIKeyID(id); setCurrentPage(1); }} />
            </>}
            {showPrimary && (
                <SearchableSelect
                    ariaLabel={t('list.filters.model')}
                    value={selectedModel}
                    onValueChange={handleSelectModel}
                    options={availableModelOptions}
                    placeholder={t('list.filters.allModels')}
                    searchPlaceholder={t('list.filters.searchModel')}
                    contentClassName="md:min-w-56"
                    emptyText={t('list.filters.noMatchingModels')}
                    searchQuery={modelSearchQuery}
                    onSearchQueryChange={setModelSearchQuery}
                    onOpenChange={setModelPickerOpen}
                    // 候选由 state 侧按 facets 远程搜索，组件不再二次本地过滤。
                    remoteSearch
                    loading={modelFacetsLoading}
                    footerHint={modelFacetsFooterHint}
                    allowCustomValue
                    customValueLabel={(query) => t('list.filters.useCustomModel', { model: query })}
                    className={cn(triggerClass, 'max-md:col-span-2')}
                />
            )}
            {showAdvanced && <>
                <SearchableSelect
                    ariaLabel={t('list.filters.endpoint')}
                    value={selectedEndpoint}
                    onValueChange={handleSelectEndpoint}
                    options={endpointOptions}
                    placeholder={t('list.filters.allEndpoints')}
                    searchPlaceholder={t('list.filters.searchEndpoint')}
                    contentClassName="md:min-w-56"
                    className={triggerClass}
                />
                <SearchableSelect
                    ariaLabel={t('list.filters.provider')}
                    value={selectedProvider}
                    onValueChange={handleSelectProvider}
                    options={providerOptions}
                    placeholder={t('list.filters.allProviders')}
                    searchPlaceholder={t('list.filters.searchProvider')}
                    contentClassName="md:min-w-56"
                    className={triggerClass}
                />
                <div
                    data-log-quick-capsules
                    className={cn(
                        'col-span-2 grid min-w-0 gap-2 max-md:pt-1',
                        isAdmin ? 'grid-cols-2 md:col-span-2 md:grid-cols-4' : 'grid-cols-1 md:col-span-1'
                    )}
                >
                    {quickCapsules.map((capsule) => (
                        <button
                            key={capsule.key}
                            type="button"
                            data-compact="true"
                            data-log-capsule={capsule.key}
                            aria-pressed={capsule.active}
                            onClick={capsule.onToggle}
                            className={cn(
                                'inline-flex h-9 min-h-0 w-full min-w-0 items-center justify-center gap-1.5 rounded-full border px-2 text-xs whitespace-nowrap transition-colors',
                                capsule.active
                                    ? 'border-primary/45 bg-primary/10 font-medium text-primary hover:bg-primary/15'
                                    : 'border-border/80 bg-muted/45 text-muted-foreground hover:border-border hover:bg-muted/80 hover:text-foreground'
                            )}
                        >
                            <span
                                aria-hidden
                                className={cn(
                                    'size-1.5 shrink-0 rounded-full transition-colors',
                                    capsule.active ? 'bg-primary' : 'bg-muted-foreground/45'
                                )}
                            />
                            <span className="truncate">{capsule.label}</span>
                        </button>
                    ))}
                </div>
            </>}
        </div>
    );
}
