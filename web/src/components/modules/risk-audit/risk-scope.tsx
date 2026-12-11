'use client';

// ② 审查范围卡：卡壳（标题 / 折叠 / 头部摘要）与「排除优先」这一句留在本层，控件全部复用
// common/policy-scope 的共享选择器（Redact / 提示词规则同一份实现），词条与矩阵文案保持 riskAudit 原样。
//
// 口径（未变）：
//   - 三档：暂停审查 / 全站生效 / 自定义范围；改动走 saveScope，范围没配齐时留在草稿里并说明原因；
//   - 「暂停审查」必须真的暂停：切到 off 的**同一次保存**里连总开关一起关掉，不能被 scopeOff 闸门
//     拦成「只有草稿、线上还在审」；之后再选范围也不擅自把总开关打开，交给用户自己开；
//   - 折叠口径：范围已配齐（启用 + 有范围 + 没被全排除）默认收起，头部一行就是人话预览；
//     未启用/未配齐时默认展开，别让人对着一张写着「还没配好」的折叠卡猜；
//   - 卡底部：一句完整预览（列出具体包含项与排除项的真实名称/ID）+「全被排除」+「排除优先」两句提醒。

import { useTranslations } from 'next-intl';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import {
    PlanChannelScopePicker, withPolicyScope,
    type PlanChannelScopeCopy, type PolicyScope, type ScopeModeLabels, type ScopeTranslate,
} from '../../common/policy-scope';
import { riskMatrixCopy } from './scope-plan-matrix';
import { scopeExcludeTargets, scopeFullyExcluded, scopePreviewText, scopeTargets, showsExcludePriority } from './scope-draft';
import { normalizePresetLocale, type PresetLocale } from './rule-presets';
import { Card, CardBody } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

/** 共享选择器的措辞覆盖：riskAudit 没为高级面板 / 残留行走词条库的部分，按页面语言给三种写法。 */
const SCOPE_COPY: Record<PresetLocale, { advanced: string; orphans: (n: number) => string; orphansClear: string }> = {
    zh_hans: {
        advanced: '高级精准配置（整方案 / 整渠道 / 排除项）',
        orphans: (n) => `${n} 个目标已失效`,
        orphansClear: '清理',
    },
    zh_hant: {
        advanced: '進階精準設定（整方案 / 整渠道 / 排除項）',
        orphans: (n) => `${n} 個目標已失效`,
        orphansClear: '清理',
    },
    en: {
        advanced: 'Advanced targeting (plans / channels / exclusions)',
        orphans: (n) => `${n} stale target${n === 1 ? '' : 's'}`,
        orphansClear: 'Clear',
    },
};

function scopeCopy(locale: string, t: ScopeTranslate): PlanChannelScopeCopy {
    const local = SCOPE_COPY[normalizePresetLocale(locale)];
    return {
        title: local.advanced,
        includes: t('scope.includes'),
        includesHint: t('scope.includesHint'),
        needInclude: t('decision.scopeNeedChannel'),
        excludes: t('scope.excludes'),
        excludesHint: t('scope.excludesHint'),
        planTitle: t('scope.planTitle'),
        channelTitle: t('scope.channelTitle'),
        comboTitle: t('scope.comboTitle'),
        pickPlan: t('scope.pickPlan'),
        searchPlan: t('scope.searchPlan'),
        noPlan: t('scope.noPlan'),
        pickPlanFirst: t('scope.pickPlanFirst'),
        pickChannelInPlan: t('scope.pickChannelInPlan'),
        pickChannel: t('decision.pickChannel'),
        pickChannels: t('decision.scopePickChannels'),
        searchChannel: t('decision.scopeSearchChannel'),
        noChannel: t('decision.scopeNoChannel'),
        empty: t('scope.groupEmpty'),
        remove: (name) => t('scope.remove', { name }),
        excludeTag: t('scope.excludeTag'),
        disabledSuffix: t('decision.disabledSuffix'),
        orphans: local.orphans,
        orphansClear: local.orphansClear,
    };
}

export function RiskScope({ state }: { state: RiskAuditState }) {
    const t = useTranslations('riskAudit');
    const { draft, saveScope, channels, plans } = state;
    const includes = scopeTargets(draft);
    const excludes = scopeExcludeTargets(draft);
    const includeCount = includes.plan_ids.length + includes.channel_ids.length + includes.plan_channels.length;
    const excludeCount = excludes.plan_ids.length + excludes.channel_ids.length + excludes.plan_channels.length;
    const configured = draft.scope === 'global' || (draft.scope === 'channels' && includeCount !== 0);
    const settled = draft.enabled && draft.scope !== 'off' && configured && !scopeFullyExcluded(draft);
    const preview = scopePreviewText(t, draft, { plans, channels });
    const sideSummary = draft.scope === 'channels' ? `+${includeCount} / −${excludeCount}` : `−${excludeCount}`;
    const modeLabels: ScopeModeLabels = {
        off: t('decision.scopeOff'),
        global: t('decision.scopeGlobal'),
        channels: t('decision.scopeChannels'),
    };
    // 共享选择器只发范围本身：这里并回完整配置；切到 off 的同一次保存里连总开关一起关。
    const applyScope = (next: PolicyScope) => {
        const merged: RequestAuditConfig = withPolicyScope(draft, next);
        saveScope(next.scope === 'off' ? { ...merged, enabled: false } : merged);
    };

    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card title={t('scope.title')} collapsible defaultOpen={!settled} summary={draft.scope === 'off' ? t('decision.scopeOff') : sideSummary}>
                <CardBody>
                    <PlanChannelScopePicker
                        mode="gateway"
                        value={draft}
                        onChange={applyScope}
                        plans={plans}
                        channels={channels}
                        lookupsReady={plans.length > 0 && channels.length > 0}
                        translate={t}
                        summary={preview}
                        matrixCopy={riskMatrixCopy(state.locale)}
                        copy={scopeCopy(state.locale, t)}
                        modeLabels={modeLabels}
                        extra={(
                            <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">
                                {t('decision.scopeTip')}
                            </p>
                        )}
                    />
                    {showsExcludePriority(draft) ? (
                        <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                            {t('scope.excludeWins')}
                        </p>
                    ) : null}
                </CardBody>
            </Card>
        </div>
    );
}
