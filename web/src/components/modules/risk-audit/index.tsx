'use client';

import { Loader2 } from 'lucide-react';
import { RuleDialog } from './rule-dialog';

import { useRiskAuditPage } from './use-risk-audit-page';
import { renderRiskMethods } from './risk-methods';
import { renderRiskRules } from './risk-rules';
import { renderRiskRecords } from './risk-records';
import { renderRiskCost } from './risk-cost';

export function RiskAudit() {
    const state = useRiskAuditPage();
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
        <div className="h-full min-h-0 w-full min-w-0 max-w-full space-y-3 overflow-hidden overflow-y-auto overscroll-contain rounded-t-3xl px-1 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4">
            {/* ① 页顶一句话 */}
            <p className="min-w-0 max-w-full break-words text-sm text-muted-foreground">{t('lead')}</p>

            {error ? (
                <p role="alert" className="min-w-0 max-w-full break-words rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {t('invalidConfig', { error })}
                </p>
            ) : null}

            {decisionsIncomplete ? (
                <p role="alert" className="min-w-0 max-w-full break-words rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {otherMethodsActive ? t('incompleteBannerDecisions') : t('incompleteBanner')}
                </p>
            ) : null}

            {renderRiskMethods(state)}
            {renderRiskRules(state)}
            {renderRiskRecords(state)}
            {renderRiskCost(state)}

            {editing ? (
                <RuleDialog
                    key={`${editing.mode}-${editing.rule.id}`}
                    mode={editing.mode}
                    rule={editing.rule}
                    others={draft.rules.filter((rule) => rule.id !== editing.rule.id)}
                    saving={setSetting.isPending}
                    onSave={upsertRule}
                    onDelete={() => removeRule(editing.rule.id)}
                    onClose={() => setEditing(null)}
                />
            ) : null}
        </div>
    );
}
