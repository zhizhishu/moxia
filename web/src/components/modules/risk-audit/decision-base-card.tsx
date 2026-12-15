'use client';

import { Sparkles } from 'lucide-react';
import { requestAuditDecisionNeedsRule } from '@/api/endpoints/request-audit';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { ConnectivityGlyph, connectivityState } from './connectivity-glyph';
import { Card, CardBody, Disclosure, Field, inputCls } from './risk-fields';
import { renderConnectivityResult } from './risk-methods';
import { DecisionTriggerControls, StageModeSeg } from './stage-controls';
import type { useRiskAuditPage } from './use-risk-audit-page';

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

export function renderDecisionBaseCard(state: RiskAuditState) {
    const { t, draft, base, setBaseDraft, pickChannel, modelOptions, connectivity } = state;
    const decisionNeedsRule = requestAuditDecisionNeedsRule(draft);
    const validTimeout = Number.isInteger(base.timeout_seconds) && base.timeout_seconds >= 1 && base.timeout_seconds <= 60;
    return (
        <Card
            step="③"
            title={t('decision.title')}
            actions={<>
                <StageModeSeg state={state} stage="decision" />
                <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                        {/* Track 12：真实的连通性测试（/v1/decisions），未选齐渠道/模型时 disabled，title 说明原因。
                            共享 btn 带 disabled:pointer-events-none，灰着的按钮自己收不到 hover，title 也挂在外面这层 span。
                            不写紧凑退出属性：手机上它就是主要操作，要保持全局 44px 底线。 */}
                        <span className="inline-flex whitespace-nowrap" title={connectivity.decision.disabledTitle || undefined}>
                            <button
                                type="button"
                                data-state={connectivityState(connectivity.decision)}
                                aria-busy={connectivity.decision.testing || undefined}
                                className={cn(btn, 'group h-9 rounded-full whitespace-nowrap transition-[color,background-color,border-color,box-shadow,transform] duration-[240ms] ease-soft active:scale-[0.97] motion-reduce:active:scale-100 data-[state=passed]:border-primary/45 data-[state=passed]:bg-primary/5 data-[state=passed]:text-primary data-[state=failed]:border-destructive/40 data-[state=failed]:bg-destructive/5 data-[state=failed]:text-destructive')}
                                disabled={connectivity.decision.disabled}
                                onClick={connectivity.decision.run}
                                title={connectivity.decision.disabledTitle || undefined}
                            >
                                <ConnectivityGlyph state={connectivityState(connectivity.decision)} />
                                <span className="inline-grid">
                                    <span aria-hidden="true" data-ghost={t('connectivity.test')} className="invisible [grid-area:1/1] before:content-[attr(data-ghost)]" />
                                    <span aria-hidden="true" data-ghost={t('connectivity.testing')} className="invisible [grid-area:1/1] before:content-[attr(data-ghost)]" />
                                    <span key={connectivity.decision.testing ? 'testing' : 'idle'} className="[grid-area:1/1] animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">{connectivity.decision.testing ? t('connectivity.testing') : t('connectivity.test')}</span>
                                </span>
                            </button>
                        </span>
                    </div>
                    <button type="button" className={cn(btnPrimary, 'h-9 max-sm:min-h-11')} onClick={state.saveBase}
                        disabled={!validTimeout || !base.channel_id || !base.model || state.setSetting.isPending || state.baseSaving || !!state.error}>
                        {t('decision.saveBase')}
                    </button>
                </div>
            </>}
        >
            <CardBody>
                <DecisionTriggerControls state={state} />
                <p className="sr-only break-words text-xs leading-5 text-muted-foreground">{t('decision.desc')}</p>
                <div className="grid min-w-0 gap-4 md:grid-cols-3 [&>*]:min-w-0">
                    <Field label={t('decision.channel')} tip={t('decision.channelTip')} hint={base.channel_id > 0 ? undefined : t('decision.channelRequired')}>
                        <SearchableSelect
                            value={base.channel_id > 0 ? String(base.channel_id) : ''}
                            onValueChange={pickChannel}
                            options={state.decisionChannelOptions ?? state.channelOptions}
                            placeholder={t('decision.pickChannel')}
                            searchPlaceholder={t('decision.searchChannel')}
                            emptyText={t('decision.noChannel')}
                            className="h-9 w-full"
                        />
                    </Field>
                    <Field label={t('decision.model')} tip={t('decision.modelTip')} hint={base.model ? undefined : t('decision.modelRequired')}>
                        <SearchableSelect
                            value={base.model.trim()}
                            onValueChange={(model) => setBaseDraft({ ...base, model })}
                            options={modelOptions}
                            placeholder={t('decision.pickModel')}
                            searchPlaceholder={t('decision.searchModel')}
                            emptyText={t('decision.noModel')}
                            className="h-9 w-full"
                            disabled={modelOptions.length === 0}
                        />
                        {state.decisionSelection.stale ? (
                            <p className="mt-2 break-all text-xs text-amber-700 dark:text-amber-400">{t('modelStale')}</p>
                        ) : state.decisionSelection.upstream ? (
                            <p className="mt-2 break-all text-xs text-muted-foreground">
                                {t('modelWire', { model: base.model.trim(), upstream: state.decisionSelection.upstream })}
                            </p>
                        ) : null}
                    </Field>
                    <Field label={t('decision.timeout')}>
                        <input type="number" min={1} max={60} step={1} value={base.timeout_seconds || ''}
                            className={inputCls} aria-label={t('decision.timeout')} aria-invalid={!validTimeout}
                            onChange={(event) => setBaseDraft({ ...base, timeout_seconds: Number(event.target.value) })} />
                        {!validTimeout && <span role="alert" className="text-xs text-destructive">{t('decision.timeoutInvalid')}</span>}
                    </Field>
                </div>
                {/* 决策方法只有参数没有规则时不会发请求：卡上直说，并附一键导入推荐规则包快捷按钮。 */}
                {decisionNeedsRule ? (
                    <div role="status" className="mt-4 flex min-w-0 max-w-full flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                        <p className="min-w-0 flex-1 break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                            {t('decision.rulesRequired')}
                        </p>
                        <button
                            type="button"
                            className={cn(btnPrimary, 'h-8 shrink-0 justify-center text-xs max-sm:min-h-11')}
                            onClick={() => state.applyPresetPack?.('gateway_essential')}
                        >
                            <Sparkles className="size-3.5 shrink-0" aria-hidden="true" />
                            <span className="min-w-0 truncate">{t('openai.importPresets')}</span>
                        </button>
                    </div>
                ) : null}
                <Disclosure className="mt-4" title={t('decision.noteTitle')}>
                    <p className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('decision.note')}</p>
                </Disclosure>
                {renderConnectivityResult(connectivity.decision, t)}
            </CardBody>
        </Card>
    );
}
