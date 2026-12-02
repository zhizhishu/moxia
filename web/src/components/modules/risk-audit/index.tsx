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
            <div className="flex h-full items-center justify-center text-muted-foreground">
                <Loader2 className="size-5 animate-spin" />
            </div>
        );
    }

    return (
        <div className="h-full min-h-0 space-y-3 overflow-y-auto overscroll-contain rounded-t-3xl px-1 pb-24 md:pb-4">
            {/* ① 页顶一句话 */}
            <p className="text-sm text-muted-foreground">{t('lead')}</p>

            {error ? (
                <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
                    {t('invalidConfig', { error })}
                </p>
            ) : null}

            {decisionsIncomplete ? (
                <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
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
