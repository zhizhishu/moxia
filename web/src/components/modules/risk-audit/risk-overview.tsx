'use client';

import { normalizePresetLocale } from './rule-presets';
import { Switch } from '@/components/ui/switch';
import { Pill } from '@/components/modules/user/components/ui-bits';
import { requestAuditEffective, serializeRequestAuditConfig } from '@/api/endpoints/request-audit';
import { refParts, scopeExcludeTargets, scopeFullyExcluded, scopePreviewText, scopeRefs, scopeTargets } from './scope-draft';
import { Card, CardBody, MetricTile } from './risk-fields';
import { ScopeDisclosure, ScopeTag } from './scope-disclosure';
import { costSeries, formatAuditCost } from './cost-series';
import { cloudTotals, cloudAmount } from './platform-expense';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

const COPY = {
    zh_hans: '平台费用',
    zh_hant: '平台費用',
    en: 'Platform cost',
};

// ① 总览（页面第一块，单独一张 Surface）：左边说人话（线上生效状态 + 范围触发器/结构化芯片 + 总开关），
// 右边是近 7 天的三格等宽 KPI（OpenAI / 决策 / 拦截，各带真每日微柱）。
//
// 关键口径（沿用既有契约）：
//   - 徽标与范围摘要只读**已保存的 config**；未保存的 draft 单独给「草稿」标签，绝不冒充线上状态。
//   - 「已生效」= 启用 + 范围非 off + （指定目标）包含非空 + 至少一种真能跑的方法
//     （决策只有渠道/模型但没有自然语言规则不算可运行）+ 显式包含没有被排除完全盖住。
//   - 计数取 GET /api/v1/request-audit/cost 的 7 天聚合：成功返回空数组才是 0；
//     请求中 / 接口报错 / 数据缺失一律显示「—」，不拿 0 冒充，也不画假柱（下方统计卡还能重试）。
//   - 长句范围摘要只在读屏里（sr-only）：可见范围由触发器 + 芯片说清楚，不重复一遍逗号长句。
//   - 本组件保持**无 hook**（测试直接 `RiskOverview({ state })` 调用），唯一的 useState 在 ScopeDisclosure 里。
export function RiskOverview({ state }: { state: RiskAuditState }) {
    const { t, draft, config, setSetting, saveConfig, channels, plans, costTotals, costQuery } = state;
    const breakdown = costQuery.data?.cloud;
    const costLabel = `${t('cost.cost7d')} · ${COPY[normalizePresetLocale(state.locale)]}`;
    const dirty = serializeRequestAuditConfig(draft) !== serializeRequestAuditConfig(config);
    // 线上是否真的在审：方法可运行 + 显式包含没有被排除完全盖住（只用于展示/徽标，不挡保存）。
    const audited = requestAuditEffective(config) && !scopeFullyExcluded(config);
    const status = !config.enabled
        ? { tone: 'off' as const, label: t('overview.stateOff') }
        : audited
            ? { tone: 'ok' as const, label: t('overview.stateOn') }
            : { tone: 'warn' as const, label: t('overview.stateInactive') };
    // 没在审的时候别拿配置摘要冒充「全站生效」：直说当前没有请求接受审查（范围卡底部仍预览配置）。
    const scopeLine = audited ? scopePreviewText(t, config, { plans, channels }) : t('overview.noAudit');
    const costReady = costQuery.isSuccess === true && Array.isArray(costQuery.data?.rows);
    const blocks = costReady && costQuery.data?.blocks_by_stage;
    const amount = (value: number) => (costReady ? String(value) : '—');
    const costError = (costQuery.error as { message?: string } | null)?.message ?? '';
    const lookups = { plans, channels };
    const includes = audited && config.scope === 'channels' ? scopeRefs(scopeTargets(config)) : [];
    const excludes = audited ? scopeRefs(scopeExcludeTargets(config)) : [];
    const series = costReady ? costSeries(state.costRows ?? []) : null;
    // 树里只能有这三颗状态 Pill（测试靠 Pill 文本断言线上状态）：触发器、芯片、−N 都不是 Pill。
    const pills = (
        <>
            <Pill tone={status.tone}><span aria-hidden="true" data-live-dot={status.tone} />{status.label}</Pill>
            {setSetting.isPending ? <Pill tone="outline">{t('overview.stateSaving')}</Pill> : null}
            {dirty && !setSetting.isPending ? <Pill tone="warn">{t('overview.stateDraft')}</Pill> : null}
        </>
    );

    return (
        <Card
            title={t('overview.title')}
            actions={(
                <div className="ml-auto flex shrink-0 items-center gap-2">
                    <span className="shrink-0 text-xs text-muted-foreground">{t('decision.master')}</span>
                    <Switch
                        checked={draft.enabled}
                        onCheckedChange={(enabled) => saveConfig({ ...draft, enabled }, enabled ? t('decision.masterOn') : t('decision.masterOff'))}
                        aria-label={t('decision.master')}
                    />
                </div>
            )}
        >
            <CardBody>
                <div className="grid min-w-0 gap-2 lg:grid-cols-[minmax(0,1fr)_minmax(0,26rem)] lg:items-center lg:gap-4">
                    <div className="flex min-w-0 flex-col justify-center">
                        {audited ? (
                            <ScopeDisclosure
                                leading={pills}
                                label={config.scope === 'global' ? t('decision.scopeGlobal') : t('decision.scopeChannels')}
                                count={config.scope === 'channels' ? t('decision.scopeSelected', { n: includes.length }) : undefined}
                                excluded={excludes.length}
                                excludedLabel={t('scope.excludeTag')}
                            >
                                {includes.map((ref, i) => (
                                    <ScopeTag key={`i-${ref.kind}-${ref.plan_id ?? 0}-${ref.id}`} index={i} tone="include" parts={refParts(t, ref, lookups)} />
                                ))}
                                {excludes.map((ref, i) => (
                                    <ScopeTag key={`e-${ref.kind}-${ref.plan_id ?? 0}-${ref.id}`} index={includes.length + i} tone="exclude" parts={refParts(t, ref, lookups)} />
                                ))}
                            </ScopeDisclosure>
                        ) : (
                            <div className="flex min-w-0 flex-wrap items-center gap-2">{pills}</div>
                        )}
                        {audited
                            ? <span className="sr-only">{scopeLine}</span>
                            : <p className="mt-2 min-w-0 break-words text-xs leading-5 text-muted-foreground">{scopeLine}</p>}
                    </div>
                    <div role="group" aria-label={costLabel} className="min-w-0">
                        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2 gap-y-1 sm:px-4 text-xs text-muted-foreground">
                            <span>{costLabel}</span>
                            <span className="min-w-0 font-medium tabular-nums text-foreground [overflow-wrap:anywhere]">
                                {!costReady ? '—' : breakdown ? cloudAmount(cloudTotals(breakdown), state.locale)
                                    : formatAuditCost(costTotals.decisionsCost ?? costTotals.cost, costTotals.unpriced, t('cost.unpriced'), costTotals.estimated > 0 ? t('cost.estimated') : '')}
                            </span>
                        </div>
                        <div className="grid min-w-0 grid-cols-3">
                            <MetricTile variant="kpi" label={t('cost.colOpenai')} value={amount(costTotals.openai)} series={series?.openai} />
                            <MetricTile variant="kpi" label={t('cost.colDecisions')} value={amount(costTotals.decisions)} series={series?.decisions} />
                            <MetricTile variant="kpi" label={t('cost.colBlocked')} value={amount(costTotals.blocked)} series={series?.blocked} />
                        </div>
                        {blocks && <p className="break-words text-xs leading-5 text-muted-foreground sm:px-4">
                            {t('overview.blocksByStage', { ...blocks })}
                        </p>}
                        {costQuery.isError ? (
                            <p role="alert" className="min-w-0 break-words px-3 pb-3 text-[11px] leading-5 text-destructive sm:px-4">
                                {t('cost.loadFailed', { error: costError })}
                            </p>
                        ) : null}
                    </div>
                </div>
            </CardBody>
        </Card>
    );
}
