'use client';

import type { CSSProperties } from 'react';
import { Loader2, Play } from 'lucide-react';
import { type AuditProbeId } from '@/api/endpoints/model-audit';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { DriftModePanel } from './DriftModePanel';
import { HlwyModePanel } from './HlwyModePanel';
import { MultiPicker } from './MultiPicker';
import { type AuditPreset,
} from './v6';
import { hlwyBaselineOptionLabel } from './hlwy';
import { matchReasonKey } from './audit-summary-meta';


import type { useAuditPageState } from './use-audit-page-state';
import type { useAuditReportView } from './use-audit-report-view';
type ViewState = ReturnType<typeof useAuditPageState> & ReturnType<typeof useAuditReportView>;
import type { useAuditPageActions } from './use-audit-page-actions';
export type AuditPageContext = ViewState & ReturnType<typeof useAuditPageActions>;
import { FingerprintPromptToggle } from './PageSideCards';
export function renderAuditParams(state: AuditPageContext) {
    const { enqueueAudit, budget, channelFilter, setChannelFilter, channels, enabledChannels, visibleChannels, setTab, setModelNamesExplicit, preset, selected, hlwyChecked, setHlwyChecked, hlwyBaselineId, setHlwyBaselineId, hlwySamples, setHlwySamples, hlwyPanelOpen, setHlwyPanelOpen, background, setBackground, submitting, channel, models, targetModels, quickReq, fullReq, quickCount, fullCount, rowReq, hlwyOn, catalogEntries, autoBaseline, effectiveBaselineId, hlwyPlanQuery, hlwyPlan, hlwyPlanError, hlwySelectedEntry, customReq, totalReq, startDisabled, startReason, chooseChannel, choosePreset, toggleProbes, submitAll } = state;
    /** 自定义里的一行勾选。ids 是这一行代表的检查（「自报身份/系统提示/怪词」是三项合一）。 */
    const renderCheckRow = (key: string, label: string, ids: readonly AuditProbeId[], options: { disabled?: boolean; reqText?: string; title?: string } = {}) => {
        const disabled = options.disabled === true;
        const checked = !disabled && ids.every((id) => selected.includes(id));
        return (
            <label key={key} title={options.title} className={cn('flex min-h-11 min-w-0 items-center gap-2 rounded-xl px-1 py-1.5 text-sm md:min-h-8', disabled && 'opacity-40')}>
                <input
                    type="checkbox"
                    checked={checked}
                    disabled={disabled}
                    onChange={(event) => toggleProbes(ids, event.target.checked)}
                />
                <span className="min-w-0 flex-1 truncate">{label}</span>
                <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{options.reqText ?? (disabled ? '—' : rowReq(ids))}</span>
            </label>
        );
    };
    const groupTitle = (index: string, title: string, tag: string) => (
        <p className="flex min-w-0 flex-wrap items-center gap-1.5 px-1 pt-1 text-xs font-semibold">
            {index} {title}
            <span className="rounded-full bg-sky-500/10 px-1.5 py-px text-[10px] font-medium text-sky-700 dark:text-sky-300">{tag}</span>
        </p>
    );
    const modelsSuffix = targetModels.length > 1 ? `（${targetModels.length} 个模型合计）` : '';
    // 四档互斥：一排等宽分段 + 下面一行当前档位的范围/次数，不再叠三张带边框的卡。
    const presetOptions: { id: AuditPreset; title: string; meta: string; desc: string; badge?: string }[] = [
        { id: 'quick', title: '快速', meta: `${quickCount} 项 · 约 ${quickReq} 次${modelsSuffix}`, desc: '通不通、上游报的用量和实际对不对得上。' },
        { id: 'full', title: '全面', meta: `${fullCount} 项 · 约 ${fullReq} 次${modelsSuffix}`, desc: '上面两项再加取数指纹（按取值习惯比对参考库）。不含数字习惯。', badge: '推荐' },
        { id: 'custom', title: '自定义', meta: `约 ${customReq} 次${modelsSuffix}`, desc: '自己在这三项里勾；数字习惯是独立模式，单独入队。' },
        { id: 'drift', title: state.t('driftPage.mode'), meta: state.t('driftPage.fixed', { calls: state.driftRepeats * 12 }), desc: state.t('driftPage.scope') },
    ];
    const activePreset = presetOptions.find((option) => option.id === preset) ?? presetOptions[0];
    const presetIndex = presetOptions.findIndex((option) => option.id === preset);
    const submitBusy = submitting || enqueueAudit.isPending || state.enqueueDrift.isPending;
    const submitIdleLabel = state.driftOn ? state.t('driftPage.submit', { count: totalReq }) : `开始检测 · ${targetModels.length} 个模型 · 约 ${totalReq} 次`;
    const submitLabel = submitBusy ? '提交中…' : submitIdleLabel;

    const renderParams = () => (
        <aside className="flex min-h-0 w-full min-w-0 max-w-full flex-col gap-3 overflow-x-clip rounded-3xl border border-border bg-card p-4 sm:p-5 md:gap-4">
            <section>
                {/* 始终单列：4/8/12 栅格下两个子 field 各占满行（不用 sm 两列：md 起 aside 只有几列，两列会挤）。 */}
                <div className="grid grid-cols-4 gap-3 md:grid-cols-8 lg:grid-cols-12">
                    <div className="col-span-4 min-w-0 md:col-span-8 lg:col-span-12">
                        <label className="mb-1 block text-xs text-muted-foreground">渠道</label>
                        <SearchableSelect
                            value={channel ? String(channel.id) : ''}
                            onValueChange={(value) => chooseChannel(Number(value))}
                            options={visibleChannels.map((item) => ({
                                value: String(item.id),
                                label: item.enabled ? item.name : `${item.name}（未启用）`,
                                keywords: `#${item.id} ${item.enabled ? '启用' : '未启用'} ${(item.selected_models ?? []).join(' ')}`,
                            }))}
                            placeholder={channels.length === 0 ? '暂无渠道' : '选择渠道'}
                            searchPlaceholder="搜渠道名 / 编号 / 模型…"
                            emptyText="没有匹配的渠道"
                            className="h-10 w-full"
                            // 触发器窄的时候弹层跟着变窄，搜索框和长渠道名就挤没了：
                            // 给弹层一个下限，同时永远不超过视口。
                            contentClassName="w-[min(max(var(--radix-popover-trigger-width),18rem),calc(100vw-1rem))]"
                            disabled={visibleChannels.length === 0}
                        />
                        <div data-compact="true" className="mt-2 grid grid-cols-3 gap-0.5 rounded-xl bg-muted p-0.5 text-xs">
                            {([
                                ['all', `全部 ${channels.length}`],
                                ['enabled', `已启用 ${enabledChannels.length}`],
                                ['disabled', `未启用 ${channels.length - enabledChannels.length}`],
                            ] as const).map(([key, label]) => (
                                <button
                                    key={key}
                                    type="button"
                                    data-compact="true"
                                    onClick={() => setChannelFilter(key)}
                                    className={cn(
                                        // 三段等宽、44 高、不折行：手机上一行放得下，不需要横向滚。
                                        'flex min-h-11 min-w-0 items-center justify-center rounded-lg px-2 whitespace-nowrap transition-colors md:min-h-8',
                                        channelFilter === key ? 'bg-raised font-medium text-foreground shadow-raised' : 'text-muted-foreground hover:text-foreground',
                                    )}
                                >
                                    {label}
                                </button>
                            ))}
                        </div>
                    </div>
                    <div className="col-span-4 min-w-0 md:col-span-8 lg:col-span-12">
                        <div className="mb-1 flex min-w-0 items-center justify-between gap-2">
                            <label className="min-w-0 block text-xs text-muted-foreground">{state.driftOn ? state.t('driftPage.modelLabel') : '模型（可多选）'}</label>
                            {!state.driftOn && models.length > 1 && (
                                <button
                                    type="button"
                                    data-compact="true"
                                    className="inline-flex min-h-11 shrink-0 items-center px-1 text-[11px] text-primary hover:underline md:min-h-6"
                                    // 「只测第一个」是明确的单选，不是「清空后回退到默认」：
                                    // 后者会让人以为没选，实际却还是测了第一个模型。
                                    onClick={() => setModelNamesExplicit(targetModels.length === models.length ? models.slice(0, 1) : [...models])}
                                >
                                    {targetModels.length === models.length ? '只测第一个' : `全选本渠道 ${models.length} 个`}
                                </button>
                            )}
                        </div>
                        <MultiPicker
                            value={targetModels}
                            max={state.driftOn ? 1 : undefined}
                            onChange={setModelNamesExplicit}
                            options={models.map((item) => ({ value: item, label: item }))}
                            placeholder={!channel ? '先选渠道' : models.length === 0 ? '该渠道没有可选模型' : '选择模型'}
                            searchPlaceholder="搜模型名…"
                            emptyText="没有匹配的模型"
                            className="w-full"
                            disabled={models.length === 0}
                            ariaLabel="选择要检测的模型"
                        />
                    </div>
                </div>
            </section>

            <section>
                <p className="mb-2 text-xs font-medium text-muted-foreground">查多细</p>
                <div
                    role="group"
                    aria-label="查多细"
                    data-slot="seg-glide"
                    style={{ '--seg-n': presetOptions.length, '--seg-i': presetIndex, '--seg-pad': '2px', '--seg-radius': '10px' } as CSSProperties}
                    className="grid w-full grid-cols-4 rounded-xl bg-muted p-0.5"
                >
                    {presetIndex >= 0 ? <span aria-hidden="true" data-seg-pill="" /> : null}
                    {presetOptions.map((option) => (
                        <button
                            key={option.id}
                            type="button"
                            aria-pressed={preset === option.id}
                            onClick={() => choosePreset(option.id)}
                            className={cn(
                                'relative min-w-0 truncate whitespace-nowrap rounded-[10px] px-2 py-1.5 text-sm font-medium transition-colors max-md:min-h-11',
                                preset === option.id ? 'text-foreground' : 'text-muted-foreground hover:text-foreground',
                            )}
                        >
                            {option.title}
                            {option.badge && <span className="ml-1 rounded-full bg-primary/15 px-1 py-px text-[10px] font-medium text-primary">{option.badge}</span>}
                        </button>
                    ))}
                </div>
                <p className="mt-2 min-w-0 text-xs leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                    <span className="font-medium text-foreground">{activePreset.meta}</span>
                    {' · '}
                    {activePreset.desc}
                </p>

                {state.driftOn && (
                    <DriftModePanel repeats={state.driftRepeats} onRepeatsChange={state.setDriftRepeats}
                        wantLogprobs={state.wantLogprobs} onWantLogprobsChange={state.setWantLogprobs}
                        plan={state.driftPlan} planLoading={state.driftPlanQuery.isFetching === true}
                        planError={state.driftPlanError} />
                )}
                {preset === 'custom' && (
                    <div data-slot="region" className="mt-3 min-w-0 space-y-3 overflow-x-clip rounded-2xl bg-surface-region p-4 [overflow-wrap:anywhere]">
                        {groupTitle('①', '指纹', '主动')}
                        <div className="grid gap-0.5">
                            {renderCheckRow('fingerprint', '取数指纹', ['fingerprint'])}
                            {selected.includes('fingerprint') && <FingerprintPromptToggle />}
                        </div>
                        {groupTitle('②', '数字习惯（独立模式）', '独立')}
                        <div className="grid gap-0.5">
                            <div className="flex min-h-11 min-w-0 items-center gap-2 rounded-xl px-1 py-1.5 text-sm md:min-h-8">
                                <input
                                    id="model-audit-hlwy-check"
                                    type="checkbox"
                                    checked={hlwyChecked}
                                    onChange={(event) => setHlwyChecked(event.target.checked)}
                                    aria-label="数字习惯"
                                />
                                <label htmlFor="model-audit-hlwy-check" className="flex min-h-11 min-w-0 flex-1 items-center">数字习惯</label>
                                <span
                                    data-compact="true"
                                    role="group"
                                    aria-label="数字习惯采样次数"
                                    data-slot="seg-glide"
                                    style={{ '--seg-n': 2, '--seg-i': hlwySamples === 100 ? 0 : 1, '--seg-pad': '2px', '--seg-radius': '6px' } as CSSProperties}
                                    className="relative inline-grid shrink-0 grid-flow-col auto-cols-fr rounded-lg bg-muted p-0.5"
                                >
                                    <span aria-hidden="true" data-seg-pill="" />
                                    {([100, 200] as const).map((n) => (
                                        <button
                                            key={n}
                                            type="button"
                                            aria-pressed={hlwySamples === n}
                                            data-compact="true"
                                            onClick={(event) => { event.preventDefault(); setHlwySamples(n); }}
                                            className={cn('relative min-h-11 min-w-11 rounded-md px-1.5 text-[11px] tabular-nums transition-colors md:min-h-6', hlwySamples === n ? 'text-foreground' : 'text-muted-foreground hover:text-foreground')}
                                        >
                                            {n} 次
                                        </button>
                                    ))}
                                </span>
                            </div>
                            {hlwyChecked && (
                                <div className="ml-6 min-w-0 space-y-2 overflow-x-clip break-words text-xs leading-5">
                                    <p>
                                        对比基准：
                                        {hlwyBaselineId ? (
                                            <span className="min-w-0 break-all font-medium">{hlwySelectedEntry ? hlwyBaselineOptionLabel(hlwySelectedEntry) : hlwyBaselineId}</span>
                                        ) : (
                                            <>
                                                <span className="font-medium">自动</span>
                                                <span className="text-muted-foreground">（{state.t(`wave1.match.${matchReasonKey(state.recommendation.reason)}`)}）</span>
                                                {autoBaseline && <span className="block min-w-0 break-all text-muted-foreground">这次会用：{hlwyBaselineOptionLabel(autoBaseline)}</span>}
                                                {!autoBaseline && catalogEntries.length > 0 && <span className="block text-amber-700">{state.t('wave1.chooseBaseline')}</span>}
                                            </>
                                        )}
                                    </p>
                                    <div className="flex flex-wrap gap-3">
                                        <button type="button" className="inline-flex min-h-11 items-center font-medium text-primary hover:underline md:min-h-6" onClick={() => setHlwyPanelOpen((v) => !v)}>
                                            {hlwyPanelOpen ? '收起' : '换 ▾'}
                                        </button>
                                        {hlwyBaselineId && (
                                            <button type="button" className="inline-flex min-h-11 items-center text-primary hover:underline md:min-h-6" onClick={() => setHlwyBaselineId('')}>
                                                改回自动
                                            </button>
                                        )}
                                    </div>
                                    {hlwyPanelOpen && (
                                        <HlwyModePanel
                                            baselineId={effectiveBaselineId}
                                            onBaselineChange={setHlwyBaselineId}
                                            samples={hlwySamples}
                                            onSamplesChange={setHlwySamples}
                                            plan={hlwyPlan}
                                            planLoading={hlwyPlanQuery.isLoading === true}
                                            planError={hlwyPlanError}
                                        />
                                    )}
                                </div>
                            )}
                        </div>
                        {groupTitle('③', 'Token', '主动')}
                        <div className="grid gap-0.5">
                            {renderCheckRow('token_delta', '一短一长两条对比', ['token_delta'])}
                        </div>
                    </div>
                )}
            </section>
            <section className="border-t border-border pt-4">
                <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-sm">
                    <label className="flex min-h-11 min-w-0 text-[13px] items-center gap-2 md:min-h-0" title="检测本来就在服务器上排队跑，关掉页面也不会停。不勾的话，提交后直接跳到「任务」看着它跑。">
                        <input type="checkbox" className="size-4 shrink-0 accent-primary" checked={background} onChange={(event) => setBackground(event.target.checked)} />
                        <span className="min-w-0">放到后台跑，关掉页面也继续</span>
                    </label>
                    <button type="button" className="inline-flex min-h-11 shrink-0 items-center text-xs text-muted-foreground hover:text-foreground md:min-h-6" onClick={() => setTab('tasks')}>
                        去「任务」看进度
                    </button>
                </div>
                {/* 全页只有一个提交动作：查多细决定它提交什么。 */}
                <Button
                    type="button"
                    className="h-12 w-full rounded-xl text-base font-semibold"
                    disabled={startDisabled}
                    onClick={() => void submitAll()}
                    title={startReason || undefined}
                >
                    {submitBusy ? <Loader2 className="size-4 animate-spin" /> : <Play className="size-4 fill-current" />}
                    <span data-slot="state-stack">
                        <span key={submitLabel} data-state-label="">{submitLabel}</span>
                        <span aria-hidden="true" data-ghost="提交中…" />
                        <span aria-hidden="true" data-ghost={submitIdleLabel} />
                    </span>
                </Button>
                {startReason && !submitting && (
                    <p className="mt-2 text-center text-xs leading-5 text-amber-700">{startReason}</p>
                )}
                <p className="mt-2 flex flex-wrap items-center justify-center gap-1 text-center text-xs text-muted-foreground">
                    {state.driftOn ? state.t('driftPage.billing') : !hlwyOn
                        ? '会真的调用上游，按正常价格计费。'
                        : hlwyPlan
                          ? state.t('wave1.hlwyBilling', { count: hlwyPlan.max_calls ?? hlwySamples })
                          : state.t('wave1.hlwyNoPlan')}
                    <span className="cursor-help text-muted-foreground/80" title="次数是估算：个别检查会多轮或重试，实际以记录为准。超时跟随渠道检测设置。">ⓘ</span>
                </p>
                {!state.driftOn && (budget || state.budgetError) && (
                    <p className="mt-1 text-center text-xs tabular-nums text-muted-foreground">
                        {budget ? state.t('wave1.publicBudget', { left: budget.remaining, limit: budget.limit }) : state.t('wave1.budgetUnavailable')}
                    </p>
                )}
            </section>
        </aside>
    );
    return renderParams();
}
