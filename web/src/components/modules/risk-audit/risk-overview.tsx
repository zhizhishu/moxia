'use client';

import { useTranslations } from 'next-intl';
import { Switch } from '@/components/ui/switch';
import { Pill } from '@/components/modules/user/components/ui-bits';
import { requestAuditEffective, serializeRequestAuditConfig } from '@/api/endpoints/request-audit';
import { scopeFullyExcluded, scopePreviewText } from './scope-draft';
import { Card, CardBody, MetricTile, compactMetricGridCls } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

// ① 总览（页面第一块）：左边 7 栏说人话（标题 + 线上生效状态 + 范围一句话 + 总开关），
// 右边 5 栏是近 7 天的三枚紧凑指标（OpenAI / 决策 / 拦截）。
//
// 关键口径（沿用既有契约）：
//   - 徽标与范围摘要只读**已保存的 config**；未保存的 draft 单独给「草稿」标签，绝不冒充线上状态。
//   - 「已生效」= 启用 + 范围非 off + （指定目标）包含非空 + 至少一种真能跑的方法
//     （决策只有渠道/模型但没有自然语言规则不算可运行）+ 显式包含没有被排除完全盖住。
//   - 计数取 GET /api/v1/request-audit/cost 的 7 天聚合：成功返回空数组才是 0；
//     请求中 / 接口报错 / 数据缺失一律显示「—」，不拿 0 冒充（下方统计卡还能重试）。
export function RiskOverview({ state }: { state: RiskAuditState }) {
    const t = useTranslations('riskAudit');
    const { draft, config, setSetting, saveConfig, channels, plans, costTotals, costQuery } = state;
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
    const amount = (value: number) => (costReady ? String(value) : '—');
    const costError = (costQuery.error as { message?: string } | null)?.message ?? '';

    return (
        <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
            <div className="col-span-4 min-w-0 max-w-full md:col-span-4 lg:col-span-7">
                <Card
                    title={t('overview.title')}
                    actions={(
                        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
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
                        <p className="min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">{t('overview.desc')}</p>
                        <div className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                            <Pill tone={status.tone}>{status.label}</Pill>
                            {setSetting.isPending ? <Pill tone="outline">{t('overview.stateSaving')}</Pill> : null}
                            {dirty && !setSetting.isPending ? <Pill tone="warn">{t('overview.stateDraft')}</Pill> : null}
                        </div>
                        <p className="mt-4 min-w-0 max-w-full break-words rounded-xl bg-muted/40 px-4 py-2 text-xs leading-5 text-foreground/90">{scopeLine}</p>
                    </CardBody>
                </Card>
            </div>
            <div className="col-span-4 flex min-w-0 max-w-full flex-col md:col-span-4 lg:col-span-5">
                <div className={compactMetricGridCls}>
                    <MetricTile label={t('cost.openaiCalls')} value={amount(costTotals.openai)} sub={t('cost.openaiCallsSub')} />
                    <MetricTile label={t('cost.decisionsCalls')} value={amount(costTotals.decisions)} sub={t('cost.decisionsCallsSub')} />
                    <MetricTile label={t('cost.blocked')} value={amount(costTotals.blocked)} sub={t('cost.blockedSub')} />
                </div>
                {costQuery.isError ? (
                    <p role="alert" className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-destructive">
                        {t('cost.loadFailed', { error: costError })}
                    </p>
                ) : null}
            </div>
        </div>
    );
}
