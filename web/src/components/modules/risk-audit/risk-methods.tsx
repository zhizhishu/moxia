'use client';

import { Activity, CircleCheck, CircleX, Loader2 } from 'lucide-react';
import { OPENAI_IMAGE_CATEGORIES, OPENAI_MODERATION_CATEGORIES, type RequestAuditConfig } from '@/api/endpoints/request-audit';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Switch } from '@/components/ui/switch';
import { HelpTip, btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { pickModelDraft, shouldPersist } from './channel-draft';
import { ChannelMultiSelect } from './channel-multiselect';
import { Card, Field, NumberField } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;
type ConnectivityView = RiskAuditState['connectivity']['decision'];

/**
 * 一次性连通性测试的行内结果（toast 只是同一件事的通知，行内留着才能边看配置边对照）：
 * 成功 = 绿色对勾 + 实际路径 + 耗时；失败 = 脱敏后的原因。
 * 390px 下必须能断行：min-w-0 / max-w-full / break-words，路径再 break-all 兜住无空格长串。
 */
function renderConnectivityResult(view: ConnectivityView, t: RiskAuditState['t']) {
    const result = view.result;
    if (!result) return null;
    if (result.ok) {
        return (
            <p className="mt-3 flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1 text-xs leading-5 text-emerald-600 dark:text-emerald-400">
                <CircleCheck className="size-4 shrink-0" aria-hidden="true" />
                <span className="min-w-0 break-words font-medium">{t('connectivity.success')}</span>
                <span className="min-w-0 max-w-full break-all font-mono">{t('connectivity.actualPath', { path: result.path })}</span>
                <span className="shrink-0 tabular-nums text-muted-foreground">{t('connectivity.elapsed', { seconds: result.seconds })}</span>
            </p>
        );
    }
    return (
        <p role="alert" className="mt-3 flex min-w-0 max-w-full items-start gap-2 text-xs leading-5 text-destructive">
            <CircleX className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
            <span className="min-w-0 max-w-full break-words">
                <span className="font-medium">{t('connectivity.failed')}</span>
                <span> · </span>
                <span className="break-words">{result.reason}</span>
            </span>
        </p>
    );
}

export function renderRiskMethods(state: RiskAuditState) {
    const { t, draft, setDraft, channels, pickChannel, mutateOpenAI, pickOpenAIChannel, toggleOpenAI, saveConfig, channelOptions, modelOptions, openaiModelOptions, connectivity } = state;
    return (<>
            {/* ② 决策模型 */}
            {/* 卡片容器在调用点封口（共享 Card 在 risk-fields.tsx，不改）：min-w-0 max-w-full overflow-hidden。 */}
            <div className="min-w-0 max-w-full overflow-x-clip">
            <Card
                title={t('decision.title')}
                desc={t('decision.desc')}
                actions={(
                    // 头部动作在 390px 下先让位：容器可缩可换行，按钮文字溢出就截断加省略号，
                    // 不再 shrink-0 硬撑（长文案的 en 下会把卡片撑宽）。
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                        {/* Track 12：真实的连通性测试（/v1/decisions），不再是灰着的示例按钮。
                            未选齐渠道/模型时 disabled，title 说明原因；在测时锁住按钮防重复提交。 */}
                        {/* 共享 btn 带 disabled:pointer-events-none，灰着的按钮自己收不到 hover，
                            title 得同时挂在外面这层 span 上（min-w-0 max-w-full 不撑宽 390px 行）。 */}
                        <span className="inline-flex min-w-0 max-w-full" title={connectivity.decision.disabledTitle || undefined}>
                            <button
                                type="button"
                                data-compact="true"
                                className={cn(btn, 'h-8 min-w-0 max-w-full')}
                                disabled={connectivity.decision.disabled}
                                onClick={connectivity.decision.run}
                                title={connectivity.decision.disabledTitle || undefined}
                            >
                                {connectivity.decision.testing
                                    ? <Loader2 className="size-4 shrink-0 animate-spin" aria-hidden="true" />
                                    : <Activity className="size-4 shrink-0" aria-hidden="true" />}
                                <span className="min-w-0 truncate">{connectivity.decision.testing ? t('connectivity.testing') : t('connectivity.test')}</span>
                            </button>
                        </span>
                        <span className="shrink-0 text-xs text-muted-foreground">{t('decision.master')}</span>
                        <Switch
                            checked={draft.enabled}
                            onCheckedChange={(enabled) => saveConfig({ ...draft, enabled }, enabled ? t('decision.masterOn') : t('decision.masterOff'))}
                            aria-label={t('decision.master')}
                        />
                    </div>
                )}
            >
                <div className="min-w-0 max-w-full px-4 py-4 sm:px-5">
                    <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3">
                        {/* 审查范围三档（用户 11-28 12:10 / 12:51）：与下面渠道/模型/阈值同一样式同一行，
                            放不下随网格自然换行但列对齐。 */}
                        <Field label={t('decision.scope')} tip={t('decision.scopeTip')}>
                            <SearchableSelect
                                value={draft.scope}
                                onValueChange={(scope) => saveConfig({ ...draft, scope: scope as RequestAuditConfig['scope'] })}
                                options={[
                                    { value: 'off', label: t('decision.scopeOff') },
                                    { value: 'global', label: t('decision.scopeGlobal') },
                                    { value: 'channels', label: t('decision.scopeChannels') },
                                ]}
                                placeholder={t('decision.scopeOff')}
                                searchPlaceholder={t('decision.scopeOff')}
                                emptyText={t('decision.scopeOff')}
                                className="h-9 w-full"
                            />
                        </Field>
                        {draft.scope === 'channels' ? (
                            <Field label={t('decision.scopePickChannels')} hint={draft.channel_ids.length === 0 ? t('decision.scopeNeedChannel') : undefined}>
                                <ChannelMultiSelect
                                    value={draft.channel_ids.map(String)}
                                    onChange={(next) => saveConfig({ ...draft, channel_ids: next.map(Number).filter((id) => id > 0) })}
                                    options={channelOptions}
                                    placeholder={t('decision.scopePickChannels')}
                                    searchPlaceholder={t('decision.scopeSearchChannel')}
                                    emptyText={t('decision.scopeNoChannel')}
                                    summary={(n) => t('decision.scopeSelected', { n })}
                                    className="h-9 w-full"
                                />
                            </Field>
                        ) : null}
                        <Field label={t('decision.channel')} tip={t('decision.channelTip')} hint={draft.channel_id > 0 ? undefined : t('decision.channelRequired')}>
                            <SearchableSelect
                                value={draft.channel_id > 0 ? String(draft.channel_id) : ''}
                                onValueChange={pickChannel}
                                options={channelOptions}
                                placeholder={t('decision.pickChannel')}
                                searchPlaceholder={t('decision.searchChannel')}
                                emptyText={t('decision.noChannel')}
                                className="h-9 w-full"
                            />
                        </Field>
                        <Field label={t('decision.model')} tip={t('decision.modelTip')} hint={draft.model ? undefined : t('decision.modelRequired')}>
                            <SearchableSelect
                                value={draft.model}
                                onValueChange={(model) => {
                                    const pick = pickModelDraft({ channel_id: draft.channel_id, model: draft.model }, model);
                                    const next = { ...draft, model: pick.model };
                                    if (shouldPersist(pick)) saveConfig(next);
                                    else setDraft(next);
                                }}
                                options={modelOptions}
                                placeholder={t('decision.pickModel')}
                                searchPlaceholder={t('decision.searchModel')}
                                emptyText={t('decision.noModel')}
                                className="h-9 w-full"
                                disabled={modelOptions.length === 0}
                            />
                        </Field>
                        <Field label={t('decision.threshold')} tip={t('decision.thresholdTip')}>
                            <div className="flex min-w-0 max-w-full items-center gap-2">
                                <NumberField
                                    className="w-full min-w-0"
                                    value={draft.threshold}
                                    max={1}
                                    step={0.05}
                                    ariaLabel={t('decision.threshold')}
                                    onCommit={(threshold) => saveConfig({ ...draft, threshold })}
                                />
                            </div>
                        </Field>
                    </div>
                    <p className="mt-3 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('decision.note')}</p>
                    {renderConnectivityResult(connectivity.decision, t)}
                </div>
            </Card>
            </div>
            {/* ②-b OpenAI 审查（next-1130-3）：本地规则之后、决策模型之前的第二种方法。
                无独立凭据——复用现有渠道的 key 调 /v1/moderations，渠道+模型必选无默认。 */}
            <div className="min-w-0 max-w-full overflow-x-clip">
            <Card
                title={t('openai.title')}
                actions={(
                    // 390px：测试按钮 + 开关同一行放不下就换行，容器自身不撑宽卡片（Track 12）。
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                        {/* OpenAI 审查的连通性测试（/v1/moderations）：方法关着时按钮灰着，
                            title 说明要先打开这个开关；灰按钮自己也收不到 hover，同样挂到外层 span。 */}
                        <span className="inline-flex min-w-0 max-w-full" title={connectivity.openai.disabledTitle || undefined}>
                            <button
                                type="button"
                                data-compact="true"
                                className={cn(btn, 'h-8 min-w-0 max-w-full')}
                                disabled={connectivity.openai.disabled}
                                onClick={connectivity.openai.run}
                                title={connectivity.openai.disabledTitle || undefined}
                            >
                                {connectivity.openai.testing
                                    ? <Loader2 className="size-4 shrink-0 animate-spin" aria-hidden="true" />
                                    : <Activity className="size-4 shrink-0" aria-hidden="true" />}
                                <span className="min-w-0 truncate">{connectivity.openai.testing ? t('connectivity.testing') : t('connectivity.test')}</span>
                            </button>
                        </span>
                        <Switch
                            checked={draft.openai != null}
                            onCheckedChange={toggleOpenAI}
                            aria-label={t('openai.toggle')}
                        />
                    </div>
                )}
                footer={<span className="min-w-0 max-w-full break-words">{t('openai.footer')} {t('openai.scopeShared')}</span>}
            >
                {/* 标题行只留标题 + 开关（同一个开关不再重复写一遍标签）；副标题落到正文里换行，
                    390px 手机宽度下不会被 truncate 截断。 */}
                <p className="min-w-0 max-w-full break-words px-4 pt-3 text-xs leading-5 text-muted-foreground sm:px-5">{t('openai.desc')}</p>
                {draft.openai ? (
                <div className="min-w-0 max-w-full px-4 py-4 sm:px-5">
                    <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12 lg:items-start [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-3">
                            <Field label={t('openai.channel')} tip={t('openai.channelTip')} hint={draft.openai.channel_id > 0 ? undefined : t('openai.channelRequired')}>
                                <SearchableSelect
                                    value={draft.openai.channel_id > 0 ? String(draft.openai.channel_id) : ''}
                                    onValueChange={pickOpenAIChannel}
                                    options={channelOptions}
                                    placeholder={t('openai.pickChannel')}
                                searchPlaceholder={t('decision.searchChannel')}
                                emptyText={t('decision.noChannel')}
                                    className="h-9 w-full"
                                />
                            </Field>
                            <Field label={t('openai.model')} tip={t('openai.modelTip')} hint={draft.openai.model ? undefined : t('openai.modelRequired')}>
                                <SearchableSelect
                                    value={draft.openai.model}
                                    onValueChange={(model) => mutateOpenAI({ model })}
                                    options={openaiModelOptions}
                                    placeholder={t('openai.pickModel')}
                                searchPlaceholder={t('decision.searchModel')}
                                    emptyText={t('decision.noModel')}
                                    className="h-9 w-full"
                                    disabled={openaiModelOptions.length === 0}
                                />
                            </Field>
                        </div>
                        <div className="mt-4 min-w-0 max-w-full">
            <div className="mb-1.5 flex h-5 min-w-0 items-center gap-1 text-xs font-medium leading-5 text-muted-foreground">
                                {t('openai.categories')}
                                <HelpTip content={t('openai.categoriesTip')} />
                            </div>
                            <div className="grid min-w-0 max-w-full grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-4">
                                {OPENAI_MODERATION_CATEGORIES.map((category) => {
                                    const value = draft.openai?.category_thresholds?.[category] ?? 0;
                                    const imageCapable = OPENAI_IMAGE_CATEGORIES.includes(category);
                                    return (
                                        <div key={category} className="flex min-w-0 max-w-full items-center gap-2">
                                            {/* 类别标签手机上占剩余宽度（truncate 带 title），桌面才固定 w-40：
                                                固定 160px + 数字框 96px 在 390px 容器里会把行/卡片顶宽。 */}
                                            <span className="flex min-w-0 flex-1 items-center gap-1 text-xs leading-5 text-muted-foreground sm:w-40 sm:flex-none" title={category}>
                                                <span className="min-w-0 truncate">{t(`openai.cat.${category.replace(/\//g, '_')}`)}</span>
                                                {imageCapable ? <span className="shrink-0 rounded bg-muted px-1 text-[10px] leading-4 text-muted-foreground">{t('openai.catImage')}</span> : null}
                                            </span>
                                            <NumberField
                                                className="h-8 w-24 shrink-0"
                                                value={value}
                                                max={1}
                                                step={0.05}
                                                ariaLabel={`${t('openai.categories')} ${category}`}
                                                onCommit={(next) => {
                                                    // 口径（与 requestaudit.evaluateModeration 一致）：
                                                    // 留空/0 = 不设阈值，用上游 categories.xxx 布尔标记；
                                                    // 只有 (0,1] 的数字才改成 score >= 阈值的覆盖判定。
                                                    // 空白绝不能被说成「不检查该类别」。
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
                            <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('openai.categoriesHint')}</p>
                            {renderConnectivityResult(connectivity.openai, t)}
                        </div>
                    </div>
                ) : (
                    <p className="min-w-0 max-w-full break-words px-4 py-6 text-sm text-muted-foreground sm:px-5">{t('openai.offHint')}</p>
                )}
            </Card>
            </div>
    </>);
}
