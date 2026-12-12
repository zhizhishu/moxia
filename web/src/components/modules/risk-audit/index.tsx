'use client';

import { Loader2 } from 'lucide-react';
import { useLocale } from 'next-intl';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { RuleDialog } from './rule-dialog';
import { ruleDialogOthers } from './rule-draft';

import { useRiskAuditPage } from './use-risk-audit-page';
import { BlockResponseCard } from './block-response-card';
import { ReplyGuardCard } from './reply-guard-card';
import { RiskOverview } from './risk-overview';
import { RiskQuickStart } from './risk-quickstart';
import { RiskScope } from './risk-scope';
import { renderRiskMethods } from './risk-methods';
import { renderRiskRules } from './risk-rules';
import { renderRiskRecords } from './risk-records';
import { renderRiskCost } from './risk-cost';

export function RiskAudit() {
    // 方案列表在页面顶层查一次（范围卡的方案 / 方案内渠道选择器要用真实方案名，自己不另查一份）。
    const { data: plans = [] } = useAccessPlanList();
    // 页面语言（provider 给的是 zh-Hans / zh-Hant / en）：预设包规则要跟着 UI 语言走，hook 自己不读 useLocale。
    const pageLocale = useLocale();
    const state = useRiskAuditPage(plans, pageLocale);
    const { t, error, isLoading, setSetting, draft, editing, setEditing, upsertRule, removeRule, decisionsIncomplete, otherMethodsActive } = state;
    if (isLoading) {
        return (
            <div className="flex h-full min-w-0 max-w-full items-center justify-center text-muted-foreground">
                <Loader2 className="size-5 animate-spin" />
            </div>
        );
    }

    return (
        // 390px 手机容器：横向封口（overflow-hidden + overflow-y-auto = x 隐藏 / y 滚动，
        // 与 prompt 页同一套外壳），宽度三件套 min-w-0 max-w-full 保证任何卡片都撑不宽页面。
        // 底部留白只在这一次给：底栏高度（Track A 维护的变量）+ 16px，桌面 md:pb-4。
        <div className="h-full min-h-0 w-full min-w-0 max-w-full overflow-hidden overflow-y-auto overscroll-contain rounded-t-3xl px-1 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
            <div className="min-w-0 max-w-full space-y-6">
            {error ? (
                <p role="alert" className="min-w-0 max-w-full break-words rounded-xl border border-destructive/30 bg-destructive/5 px-4 py-2 text-sm text-destructive">
                    {t('invalidConfig', { error })}
                </p>
            ) : null}

            {decisionsIncomplete ? (
                <p role="alert" className="min-w-0 max-w-full break-words rounded-xl border border-destructive/30 bg-destructive/5 px-4 py-2 text-sm text-destructive">
                    {otherMethodsActive ? t('incompleteBannerDecisions') : t('incompleteBanner')}
                </p>
            ) : null}

            {/* ① 总览 → ② 快速开始（推荐规则预设包）→ ③ 范围 → ④ 决策模型 / OpenAI → ⑤ 拦截反馈 → ⑥ 流中实时刹停 → ⑦ 规则 → ⑧ 拦截记录 → ⑨ 费用 */}
            <RiskOverview state={state} />
            <RiskQuickStart state={state} />
            <RiskScope state={state} />
            {renderRiskMethods(state)}
            <BlockResponseCard state={state} />
            <ReplyGuardCard config={draft} onUpdate={state.saveConfig} disabled={setSetting.isPending} />
            {renderRiskRules(state)}
            {renderRiskRecords(state)}
            {renderRiskCost(state)}
            </div>

            {editing ? (
                <RuleDialog
                    key={`${editing.mode}-${editing.rule.id}`}
                    mode={editing.mode}
                    rule={editing.rule}
                    others={ruleDialogOthers(editing.mode, editing.rule, draft.rules)}
                    saving={setSetting.isPending}
                    onSave={upsertRule}
                    onDelete={() => removeRule(editing.rule.id)}
                    onClose={() => setEditing(null)}
                />
            ) : null}
        </div>
    );
}
