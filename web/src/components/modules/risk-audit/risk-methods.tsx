'use client';

import { CircleCheck, CircleX, Sparkles } from 'lucide-react';
import { OPENAI_IMAGE_CATEGORIES, OPENAI_MODERATION_CATEGORIES, requestAuditDecisionNeedsRule } from '@/api/endpoints/request-audit';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Switch } from '@/components/ui/switch';
import { HelpTip, btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { pickModelDraft, shouldPersist } from './channel-draft';
import { ConnectivityGlyph, connectivityState } from './connectivity-glyph';
import { Card, CardBody, Disclosure, Field, NumberField, halfFieldGridCls } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;
type ConnectivityView = RiskAuditState['connectivity']['decision'];

/** 预设包按钮文案：locale JSON 本轮锁定，按页面当前语言给三种写法（未知语言回英文，不新增词条键）。 */
function recommendedRulesLabel(locale = 'en'): string {
    const tag = locale.toLowerCase().replace('_', '-');
    if (tag.startsWith('zh-hant')) return '一鍵匯入推薦規則';
    if (tag.startsWith('zh')) return '一键导入推荐规则';
    return 'Load recommended rules';
}

/** OpenAI 方法关着时的头部摘要（同上：按页面语言给三种写法，未知语言回英文）。 */
function offLabel(locale = 'en'): string {
    const tag = locale.toLowerCase().replace('_', '-');
    if (tag.startsWith('zh-hant')) return '未啟用';
    if (tag.startsWith('zh')) return '未启用';
    return 'Off';
}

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

// ③ 两张引擎卡并排：决策在左、OpenAI 在右，md 各 4 栏、lg 各 6 栏对称；手机上各自占满一行。
// 字段用 4/8/12 栅格；OpenAI 的 13 个类别阈值默认折叠在 Disclosure 里，标题上带「已自定义 n 项」。
// 两张卡都可折叠：配齐且没测试结果时默认收起，头部一行写清当前选中（OpenAI 关着就写「未启用」）；
// 未配齐或测试结果到达后自动展开（Card 的 defaultOpen 由 false→true 会展开一次），不让人对着收起卡猜结果。
// 决策卡没有开关：后端只有一条决策配置，没有独立启停（不造不存在的开关）；
// 它是否真会调用 /v1/decisions 由「总开关 + 渠道/模型 + 启用规则」共同决定。
export function renderRiskMethods(state: RiskAuditState) {
    const { t, draft, setDraft, pickChannel, mutateOpenAI, pickOpenAIChannel, toggleOpenAI, saveConfig, modelOptions, openaiModelOptions, connectivity } = state;
    // 决策方法要有「启用 + 自然语言说明非空」的规则才会真调 /v1/decisions：卡上先说清楚（保存时也会提示）。
    const decisionNeedsRule = requestAuditDecisionNeedsRule(draft);
    const customCategories = OPENAI_MODERATION_CATEGORIES.filter((category) => (draft.openai?.category_thresholds?.[category] ?? 0) > 0).length;
    const decisionReady = draft.channel_id > 0 && draft.model.trim() !== '' && !decisionNeedsRule;
    const openaiModel = (draft.openai?.model ?? '').trim();
    const openaiReady = draft.openai != null && draft.openai.channel_id > 0 && openaiModel !== '';
    // 测试结果到达 / 需要补填时自动展开（Card 的 defaultOpen 由 false→true 会展开一次）。
    const decisionOpen = !decisionReady || Boolean(connectivity.decision.result);
    const openaiOpen = (draft.openai != null && !openaiReady) || Boolean(connectivity.openai.result);
    const decisionSummary = draft.channel_id > 0 ? `#${draft.channel_id} · ${draft.model.trim() || '—'}` : undefined;
    const openaiSummary = draft.openai
        ? `#${draft.openai.channel_id} · ${openaiModel || '—'}${customCategories > 0 ? ` · ${t('openai.categoriesCount', { n: customCategories })}` : ''}`
        : offLabel(state.locale);
    return (
        <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
            <div className="col-span-4 min-w-0 max-w-full md:col-span-4 lg:col-span-6">
                <Card
                    title={t('decision.title')}
                    collapsible
                    defaultOpen={decisionOpen}
                    summary={decisionSummary}
                    actions={(
                        // 锁定：两张卡的动作行是同一个两列栅格（各一处）：第 1 列测试按钮，第 2 列开关或占位。
                        // 按钮列走 auto（按钮自身 whitespace-nowrap、不 truncate），第 2 列定宽 2rem（手机 2.75rem）。
                        <div className="grid shrink-0 grid-cols-[auto_2rem] items-center gap-2 max-sm:grid-cols-[auto_2.75rem]">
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
                            {/* 决策方法没有独立启停（只有一条决策配置），第 2 列留同宽占位，保证两张卡按钮与模型摘要对齐。 */}
                            <span aria-hidden="true" />
                        </div>
                    )}
                >
                    <CardBody>
                        <p className="min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">{t('decision.desc')}</p>
                        <div className={cn(halfFieldGridCls, 'mt-4')}>
                            <Field label={t('decision.channel')} tip={t('decision.channelTip')} hint={draft.channel_id > 0 ? undefined : t('decision.channelRequired')}>
                                <SearchableSelect
                                    value={draft.channel_id > 0 ? String(draft.channel_id) : ''}
                                    onValueChange={pickChannel}
                                    options={state.decisionChannelOptions ?? state.channelOptions}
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
                        {/* 决策方法只有参数没有规则时不会发请求：卡上直说，并附一键导入推荐规则包快捷按钮。 */}
                        {decisionNeedsRule ? (
                            <div role="status" className="mt-4 flex min-w-0 max-w-full flex-col gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-2 sm:flex-row sm:items-center sm:justify-between">
                                <p className="min-w-0 flex-1 break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                                    {t('decision.rulesRequired')}
                                </p>
                                <button
                                    type="button"
                                    className={cn(btnPrimary, 'h-8 shrink-0 justify-center text-xs max-sm:min-h-11')}
                                    onClick={() => state.applyPresetPack?.('gateway_essential')}
                                >
                                    <Sparkles className="size-3.5 shrink-0" aria-hidden="true" />
                                    <span className="min-w-0 truncate">{recommendedRulesLabel(state.locale)}</span>
                                </button>
                            </div>
                        ) : null}
                        {/* 技术口径（取样 24 KB / 2 秒 / sha256 缓存）收进折叠区：默认不占版面，要看再展开。 */}
                        <Disclosure className="mt-4" title={t('decision.noteTitle')}>
                            <p className="min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{t('decision.note')}</p>
                        </Disclosure>
                        {renderConnectivityResult(connectivity.decision, t)}
                    </CardBody>
                </Card>
            </div>
            <div className="col-span-4 min-w-0 max-w-full md:col-span-4 lg:col-span-6">
                {/* OpenAI 审查：第二种方法；无独立凭据——复用现有渠道的 key 调 /v1/moderations。 */}
                <Card
                    title={t('openai.title')}
                    collapsible
                    defaultOpen={openaiOpen}
                    summary={openaiSummary}
                    actions={(
                        <div className="grid shrink-0 grid-cols-[auto_2rem] items-center gap-2 max-sm:grid-cols-[auto_2.75rem]">
                            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                                {/* 方法关着时按钮灰着，title 说明要先打开这个开关；同样保留手机 44px 底线。 */}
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
                            <Switch
                                checked={draft.openai != null}
                                onCheckedChange={toggleOpenAI}
                                aria-label={t('openai.toggle')}
                            />
                        </div>
                    )}
                >
                    <CardBody>
                        <p className="min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">{t('openai.desc')}</p>
                        {draft.openai ? (<>
                            <div className={cn(halfFieldGridCls, 'mt-4')}>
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
                            {/* 13 个类别阈值默认折叠：标题带「已自定义 n 项」，展开才占版面。 */}
                            <Disclosure
                                className="mt-4"
                                title={t('openai.categories')}
                                summary={t('openai.categoriesCount', { n: customCategories })}
                                aside={<HelpTip content={t('openai.categoriesTip')} />}
                            >
                                <div className="grid min-w-0 max-w-full grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-8 [&>*]:lg:col-span-6">
                                    {OPENAI_MODERATION_CATEGORIES.map((category) => {
                                        const value = draft.openai?.category_thresholds?.[category] ?? 0;
                                        const imageCapable = OPENAI_IMAGE_CATEGORIES.includes(category);
                                        return (
                                            <div key={category} className="flex min-w-0 max-w-full items-center gap-2">
                                                {/* 标签占剩余宽度（truncate 带 title），输入框定宽 80px：在半宽卡 2 列及 390px 单列都绝不顶宽。 */}
                                                <span className="flex min-w-0 flex-1 items-center gap-1 text-xs leading-5 text-muted-foreground" title={category}>
                                                    <span className="min-w-0 truncate">{t(`openai.cat.${category.replace(/\//g, '_')}`)}</span>
                                                    {imageCapable ? <span className="shrink-0 rounded bg-muted px-1 text-[10px] leading-4 text-muted-foreground">{t('openai.catImage')}</span> : null}
                                                </span>
                                                <NumberField
                                                    className="h-8 w-20 shrink-0"
                                                    value={value}
                                                    max={1}
                                                    step={0.05}
                                                    ariaLabel={`${t('openai.categories')} ${category}`}
                                                    onCommit={(next) => {
                                                        // 口径（与 requestaudit.evaluateModeration 一致）：留空/0 = 不设阈值，
                                                        // 用上游 categories.xxx 布尔标记；只有 (0,1] 才改成 score >= 阈值的覆盖判定。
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
                            </Disclosure>
                        </>) : (
                            <p className="mt-4 min-w-0 max-w-full break-words text-sm text-muted-foreground">{t('openai.offHint')}</p>
                        )}
                        {draft.openai ? renderConnectivityResult(connectivity.openai, t) : null}
                    </CardBody>
                </Card>
            </div>
        </div>
    );
}
