'use client';

import { CircleCheck, CircleX } from 'lucide-react';
import { OPENAI_IMAGE_CATEGORIES, OPENAI_MODERATION_CATEGORIES } from '@/api/endpoints/request-audit';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { HelpTip, btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { ConnectivityGlyph, connectivityState } from './connectivity-glyph';
import { Card, CardBody, Disclosure, Field, NumberField, halfFieldGridCls } from './risk-fields';
import { normalizePresetLocale } from './rule-presets';

import { StageModeSeg } from './stage-controls';
import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;
type ConnectivityView = RiskAuditState['connectivity']['decision'];

/**
 * 一次性连通性测试的行内结果（toast 只是同一件事的通知，行内留着才能边看配置边对照）：
 * 成功 = 绿色对勾 + 实际路径 + 耗时；失败 = 脱敏后的原因。
 * 390px 下必须能断行：min-w-0 / max-w-full / break-words，路径再 break-all 兜住无空格长串。
 */
export function renderConnectivityResult(view: ConnectivityView, t: RiskAuditState['t']) {
    const result = view.result;
    if (!result) return null;
    if (result.ok) {
        return (
            <p className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1 text-xs leading-5 text-emerald-600 dark:text-emerald-400 animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
                <CircleCheck className="size-4 shrink-0" aria-hidden="true" />
                <span className="min-w-0 break-words font-medium">{t('connectivity.success')}</span>
                <span className="min-w-0 max-w-full break-all font-mono">{t('connectivity.actualPath', { path: result.path })}</span>
                <span className="shrink-0 tabular-nums text-muted-foreground">{t('connectivity.elapsed', { seconds: result.seconds })}</span>
            </p>
        );
    }
    return (
        <p role="alert" className="mt-4 flex min-w-0 max-w-full items-start gap-2 text-xs leading-5 text-destructive animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">
            <CircleX className="mt-1 size-4 shrink-0" aria-hidden="true" />
            <span className="min-w-0 max-w-full break-words">
                <span className="font-medium">{t('connectivity.failed')}</span>
                <span> · </span>
                <span className="break-words">{result.reason}</span>
            </span>
        </p>
    );
}

const COPY = {
    zh_hans: '免费接口 · 多图逐张审查（最多 4 张）',
    zh_hant: '免費介面 · 多圖逐張審查（最多 4 張）',
    en: 'Free API · Checks up to 4 images individually',
};

export function renderOpenAIMethodCard(state: RiskAuditState) {
    const { t, draft, mutateOpenAI, pickOpenAIChannel, openaiModelOptions, connectivity } = state;
    const customCategories = OPENAI_MODERATION_CATEGORIES.filter((category) => (draft.openai?.category_thresholds?.[category] ?? 0) > 0).length;
    const openaiModel = (draft.openai?.model ?? '').trim();
    const openaiSummary = draft.openai && draft.openai.mode !== 'off'
        ? `#${draft.openai.channel_id} · ${openaiModel || '—'}${customCategories > 0 ? ` · ${t('openai.categoriesCount', { n: customCategories })}` : ''}`
        : t('overview.stateOff');
    return (
        <Card
            step="②"
            title={t('openai.title')}
            collapsible
            defaultOpen
            summary={openaiSummary}
            actions={<>
                <StageModeSeg state={state} stage="openai" />
                <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                        <span className="inline-flex whitespace-nowrap" title={connectivity.openai.disabledTitle || undefined}>
                            <button
                                type="button"
                                data-state={connectivityState(connectivity.openai)}
                                aria-busy={connectivity.openai.testing || undefined}
                                className={cn(btn, 'group h-9 rounded-full whitespace-nowrap transition-[color,background-color,border-color,box-shadow,transform] duration-[240ms] ease-soft active:scale-[0.97] motion-reduce:active:scale-100 data-[state=passed]:border-primary/45 data-[state=passed]:bg-primary/5 data-[state=passed]:text-primary data-[state=failed]:border-destructive/40 data-[state=failed]:bg-destructive/5 data-[state=failed]:text-destructive')}
                                disabled={connectivity.openai.disabled}
                                onClick={connectivity.openai.run}
                                title={connectivity.openai.disabledTitle || undefined}
                            >
                                <ConnectivityGlyph state={connectivityState(connectivity.openai)} />
                                <span className="inline-grid">
                                    <span aria-hidden="true" data-ghost={t('connectivity.test')} className="invisible [grid-area:1/1] before:content-[attr(data-ghost)]" />
                                    <span aria-hidden="true" data-ghost={t('connectivity.testing')} className="invisible [grid-area:1/1] before:content-[attr(data-ghost)]" />
                                    <span key={connectivity.openai.testing ? 'testing' : 'idle'} className="[grid-area:1/1] animate-[reveal-in_240ms_var(--motion-enter-ease)] motion-reduce:animate-none">{connectivity.openai.testing ? t('connectivity.testing') : t('connectivity.test')}</span>
                                </span>
                            </button>
                        </span>
                    </div>
                </div>
            </>}
        >
            <CardBody>
                <p className="sr-only break-words text-xs leading-5 text-muted-foreground">{t('openai.toggle')} · {t('openai.desc')}</p>
                <p className="mb-4 text-xs leading-5 text-muted-foreground">{COPY[normalizePresetLocale(state.locale)]}</p>
                {draft.openai && draft.openai.mode !== 'off' ? (<>
                    <div className={halfFieldGridCls}>
                        <Field label={t('openai.channel')} tip={t('openai.channelTip')} hint={draft.openai.channel_id > 0 ? undefined : t('openai.channelRequired')}>
                            <SearchableSelect
                                value={draft.openai.channel_id > 0 ? String(draft.openai.channel_id) : ''}
                                onValueChange={pickOpenAIChannel}
                                options={state.openaiChannelOptions ?? state.channelOptions}
                                placeholder={t('openai.pickChannel')}
                                searchPlaceholder={t('decision.searchChannel')}
                                emptyText={t('decision.noChannel')}
                                className="h-9 w-full"
                            />
                        </Field>
                        <Field label={t('openai.model')} tip={t('openai.modelTip')} hint={draft.openai.model ? undefined : t('openai.modelRequired')}>
                            <SearchableSelect
                                value={openaiModel}
                                onValueChange={(model) => mutateOpenAI({ model })}
                                options={openaiModelOptions}
                                placeholder={t('openai.pickModel')}
                                searchPlaceholder={t('decision.searchModel')}
                                emptyText={t('decision.noModel')}
                                className="h-9 w-full"
                                disabled={openaiModelOptions.length === 0}
                            />
                            {state.openaiSelection.stale ? (
                                <p className="mt-2 break-all text-xs text-amber-700 dark:text-amber-400">{t('modelStale')}</p>
                            ) : state.openaiSelection.upstream ? (
                                <p className="mt-2 break-all text-xs text-muted-foreground">
                                    {t('modelWire', { model: openaiModel, upstream: state.openaiSelection.upstream })}
                                </p>
                            ) : null}
                        </Field>
                    </div>
                    <Disclosure
                        defaultOpen
                        className="mt-4"
                        title={t('openai.categories')}
                        summary={customCategories > 0 ? t('openai.categoriesCount', { n: customCategories }) : t('openai.categoriesDefault')}
                        aside={<HelpTip content={t('openai.categoriesHint')} />}
                    >
                        <p className="mb-2 text-xs leading-5 text-muted-foreground">{t('openai.thresholdGuide')}</p>
                        <div className="grid min-w-0 max-w-full grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-8 [&>*]:lg:col-span-6">
                            {OPENAI_MODERATION_CATEGORIES.map((category) => {
                                const value = draft.openai?.category_thresholds?.[category] ?? 0;
                                const imageCapable = OPENAI_IMAGE_CATEGORIES.includes(category);
                                return (
                                    <div key={category} className="flex min-w-0 max-w-full items-center gap-2">
                                        <span className="flex min-w-0 flex-1 items-center gap-1 text-xs leading-5 text-muted-foreground" title={category}>
                                            <span className="min-w-0 truncate">{t(`openai.cat.${category.replace(/\//g, '_')}`)}</span>
                                            {imageCapable ? <span className="shrink-0 rounded bg-muted px-1 text-[10px] leading-4 text-muted-foreground">{t('openai.catImage')}</span> : null}
                                        </span>
                                        <NumberField
                                            placeholder={t('openai.officialDefault')}
                                            className="h-8 w-32 max-w-[48%] shrink-0 border-transparent bg-muted/40 px-2 text-right focus:border-ring focus:ring-[3px] focus:ring-ring/50"
                                            value={value}
                                            max={1}
                                            step={0.05}
                                            ariaLabel={`${t('openai.categories')} ${category}`}
                                            onCommit={(next) => {
                                                const thresholds = { ...(draft.openai?.category_thresholds ?? {}) };
                                                if (next > 0) thresholds[category] = next;
                                                else delete thresholds[category];
                                                mutateOpenAI({ category_thresholds: thresholds });
                                            }}
                                        />
                                    </div>
                                );
                            })}
                        </div>
                    </Disclosure>
                </>) : <p className="text-sm text-muted-foreground">{t('overview.stateOff')}</p>}
                {draft.openai && draft.openai.mode !== 'off' ? renderConnectivityResult(connectivity.openai, t) : null}
            </CardBody>
        </Card>
    );
}
