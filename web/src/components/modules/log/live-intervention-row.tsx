'use client';

import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { SearchableSelect, type SearchableSelectOption } from '@/components/ui/searchable-select';
import { ChevronRight, Loader2, RotateCw, X } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { InterventionSnapshot } from '@/api/endpoints/intervention';

// 自动救援（干预）行的单一实现：整页形态（LiveTab 的滚动视口里）与嵌入形态（可折叠面板的
// max-h 视口里）共用这一份字段与操作代码，两种布局不各写一份，权限/中止/指定重试行为也不会分叉。
//
// A01：候选渠道由调用方按「服务端给的 allowed_channels」算好传进来（档外渠道一个都不列），
// 档内目标模型也只读展示——操作员不能再自填一个模型名把请求带出原方案。

export type InterventionDraft = {
    channelID: string;
    keyID: string;
    modelName: string;
};

/** 一条可选的救援候选：渠道 + 该渠道在这一档里的目标模型 + 可选的 Key 列表。 */
export type InterventionCandidate = {
    id: number;
    name: string;
    /** 已解析的首发线上模型；不能从输入框覆盖。 */
    modelName: string;
    keys: { id: number; remark?: string }[];
};

export interface LiveInterventionRowOptions {
    draft: InterventionDraft;
    /** 只含本行允许的候选（A01）；空数组表示原方案此刻什么都不许。 */
    candidates: InterventionCandidate[];
    /** 这条救援正在被中止。 */
    stopping: boolean;
    /** 这条救援正在被「指定渠道重试」。 */
    retrying: boolean;
    t: ReturnType<typeof useTranslations>;
    onDraftChange: (patch: Partial<InterventionDraft>) => void;
    onRetry: () => void;
    onAbort: () => void;
}

export function renderLiveInterventionRow(intervention: InterventionSnapshot, options: LiveInterventionRowOptions) {
    const { draft, candidates, stopping, retrying, t, onDraftChange, onRetry, onAbort } = options;
    const pairValue = (candidate: InterventionCandidate) => JSON.stringify([candidate.id, candidate.modelName]);
    const selectedCandidate = candidates.find((candidate) => candidate.id === Number(draft.channelID) && candidate.modelName === draft.modelName);
    const enabledKeys = selectedCandidate?.keys ?? [];
    const channelSelectOptions: SearchableSelectOption[] = [
        { value: '', label: t('channel') },
        ...candidates.map((candidate) => ({ value: pairValue(candidate), label: `${candidate.name} · ${candidate.modelName}` })),
    ];
    const keySelectOptions: SearchableSelectOption[] = [
        { value: '', label: t('key') },
        ...enabledKeys.map((key) => ({ value: String(key.id), label: key.remark || `Key #${key.id}` })),
    ];
    // 档内救援必须有渠道 + Key 才能提交（后端要按这对组合重核后再发上游）。
    const canRetry = enabledKeys.some((key) => key.id === Number(draft.keyID)) && !retrying;
    const modelValue = selectedCandidate?.modelName || intervention.request_model;

    return (
        <div key={intervention.id} className="flex min-w-0 max-w-full items-start gap-2 rounded-xl border border-amber-500/35 bg-background dark:bg-muted p-1">
            <details className="group min-w-0 flex-1">
                <summary className="grid min-h-11 min-w-0 max-w-full cursor-pointer list-none grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-1 rounded-lg px-2 outline-none hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring sm:min-h-8 sm:grid-cols-[minmax(0,1fr)_auto_auto] sm:gap-x-3">
                    <span className="flex min-w-0 items-center gap-2">
                        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground transition-transform duration-200 ease-out group-open:rotate-90 group-hover:text-foreground" />
                        <Badge className="shrink-0 bg-amber-500 text-[10px] text-amber-950">
                            {t('rescue')}
                        </Badge>
                        <span className="min-w-0 truncate font-mono text-xs" title={intervention.request_model}>
                            {intervention.request_model || 'unknown'}
                        </span>
                    </span>
                    <span className="shrink-0 text-xs text-amber-600 dark:text-amber-300">
                        {t('retryRound', { count: intervention.rescue_round ?? 1 })}
                    </span>
                    {/* waiting_for 是后端原样文案（可能很长）：390px 独占整行并截断，不许把行撑宽。 */}
                    <span className="col-span-2 min-w-0 truncate text-xs tabular-nums text-muted-foreground sm:col-span-1 sm:text-right">
                        {intervention.waiting_for}
                    </span>
                </summary>
                <div className="details-content min-w-0 max-w-full space-y-2 px-2 pb-2 pt-1 text-xs">
                    <p className="break-all text-muted-foreground">{intervention.endpoint} · {intervention.id}{intervention.status ? ` · ${intervention.status}` : ''}</p>
                    {intervention.next_retry_at && (
                        <p className="tabular-nums text-muted-foreground">下次重试 {new Date(intervention.next_retry_at).toLocaleTimeString()}</p>
                    )}
                    {intervention.last_error && (
                        <p className="break-words text-destructive">{intervention.last_error}</p>
                    )}
                    {intervention.attempts?.length > 0 && (
                        <div className="divide-y divide-border rounded border border-border bg-secondary dark:bg-background px-2 py-1">
                            {intervention.attempts.slice(-3).map((attempt, index) => (
                                <div key={`${attempt.channel_id}-${index}`} className="flex min-w-0 flex-wrap justify-between gap-2 py-1">
                                    <span className="min-w-0 truncate">
                                        {attempt.channel_name || `ch#${attempt.channel_id}`} · {attempt.status}
                                    </span>
                                    <span className="tabular-nums text-muted-foreground">{attempt.duration}ms</span>
                                </div>
                            ))}
                        </div>
                    )}
                    <details className="space-y-2">
                        <summary className="cursor-pointer font-medium text-muted-foreground hover:text-foreground">
                            {t('override')}
                        </summary>
                        {candidates.length === 0 ? (
                            <p className="break-words pt-1 text-destructive">{t('noAllowedChannel')}</p>
                        ) : (
                            <div className="grid grid-cols-1 gap-2 pt-1 sm:grid-cols-2">
                                <SearchableSelect
                                    ariaLabel={t('channel')}
                                    value={selectedCandidate ? pairValue(selectedCandidate) : ''}
                                    onValueChange={(value) => {
                                        const next = candidates.find((candidate) => pairValue(candidate) === value);
                                        onDraftChange({ channelID: next ? String(next.id) : '', keyID: '', modelName: next?.modelName ?? '' });
                                    }}
                                    options={channelSelectOptions}
                                    placeholder={t('channel')}
                                    className="h-8 max-sm:min-h-11 min-w-0"
                                />
                                <SearchableSelect
                                    ariaLabel={t('key')}
                                    value={draft.keyID}
                                    onValueChange={(value) => onDraftChange({ keyID: value })}
                                    options={keySelectOptions}
                                    placeholder={t('key')}
                                    disabled={!selectedCandidate}
                                    className="h-8 max-sm:min-h-11 min-w-0"
                                />
                                <span
                                    aria-label={t('model')}
                                    className="flex h-8 min-w-0 items-center truncate rounded-md border border-input bg-muted px-2 font-mono text-xs text-muted-foreground"
                                    title={modelValue}
                                >
                                    {modelValue}
                                </span>
                                <Button
                                    size="sm"
                                    variant="outline"
                                    className="h-8"
                                    onClick={onRetry}
                                    disabled={!canRetry}
                                >
                                    <RotateCw className="size-3.5" />
                                    {t('retry')}
                                </Button>
                            </div>
                        )}
                    </details>
                </div>
            </details>
            {/* 中止按钮在 summary 之外：点它不会顺手展开/收起这一行。手机 44px 热区（Button 基类
                的 max-sm:min-h-11/min-w-11 + size-11 双保险），桌面回到 32px 紧凑尺寸。 */}
            <Button
                variant="ghost"
                size="icon"
                className="size-11 shrink-0 text-destructive hover:text-destructive sm:size-8"
                disabled={stopping}
                onClick={(event) => { event.stopPropagation(); onAbort(); }}
                title={t('stop')}
                aria-label={t('stop')}
                aria-busy={stopping}
            >
                {stopping ? <Loader2 className="size-4 animate-spin sm:size-3.5" /> : <X className="size-4 sm:size-3.5" />}
            </Button>
        </div>
    );
}
