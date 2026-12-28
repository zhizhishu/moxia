'use client';

import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { fetchLogById } from '@/api/endpoints/log';
import { blankRequestAuditRule } from '@/api/endpoints/request-audit';
import { PET_DRAFT } from '../admin-pet/assistant';
import { LogCard } from '../log/Item';
import { useRiskAuditPreset } from './risk-audit-preset';
import { Loader2 } from 'lucide-react';
import { useLocale } from 'next-intl';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { RuleDialog } from './rule-dialog';
import { ruleDialogOthers } from './rule-draft';

import { useRiskAuditPage } from './use-risk-audit-page';
import { RiskOverview } from './risk-overview';
import { RiskTabs, type RiskAuditTab } from './risk-tabs';

export function RiskAudit({ initialTab }: { initialTab?: RiskAuditTab } = {}) {
    // 方案列表在页面顶层查一次（范围卡的方案 / 方案内渠道选择器要用真实方案名，自己不另查一份）。
    const { data: plans = [] } = useAccessPlanList();
    // 页面语言（provider 给的是 zh-Hans / zh-Hant / en）：预设包规则要跟着 UI 语言走，hook 自己不读 useLocale。
    const pageLocale = useLocale();
    const [preset] = useState(() => useRiskAuditPreset.getState().logId);
    const pending = useRiskAuditPreset((value) => value.logId);
    const state = useRiskAuditPage(plans, pageLocale, preset);
    const { setRecordLogID, setDetailLogID, setRecordsPage } = state;
    useEffect(() => {
        if (!pending) return;
        setDetailLogID(undefined);
        setRecordLogID(pending);
        setRecordsPage(1);
        useRiskAuditPreset.setState({ logId: undefined });
    }, [pending, setRecordLogID, setDetailLogID, setRecordsPage]);
    const detail = useQuery({
        queryKey: ['relay-log-detail', state.detailLogID],
        enabled: !!state.detailLogID,
        queryFn: () => fetchLogById(state.detailLogID!),
        retry: false,
    });
    const { t, error, isLoading, setSetting, draft, editing, setEditing, upsertRule, removeRule, decisionsIncomplete, otherMethodsActive } = state;
    useEffect(() => {
        if (isLoading || error || editing || state.baseSaving || setSetting.isPending) return;
        const prepare = (event: Event) => {
            const text: unknown = (event as CustomEvent).detail;
            if (typeof text !== 'string' || !text.trim()) return;
            const used = new Set(draft.rules.map(rule => rule.id));
            let n = draft.rules.length + 1;
            while (used.has('r' + n)) n++;
            // A preview is never a write. Require explicit targets and administrator review.
            const rule = blankRequestAuditRule(n, draft.threshold);
            setEditing({ mode: 'create', rule: { ...rule, enabled: false, instructions: text.trim(),
                action: 'warn', targets: {}, name: '小墨建议 · ' + rule.id } });
            event.preventDefault();
        };
        window.addEventListener(PET_DRAFT, prepare);
        return () => window.removeEventListener(PET_DRAFT, prepare);
    }, [draft, editing, error, isLoading, setEditing, setSetting.isPending, state.baseSaving]);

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
            <div className="min-w-0 max-w-full space-y-4">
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

            <RiskOverview state={state} />
            <fieldset disabled={state.baseSaving || !!error} className="min-w-0 space-y-4">
                <RiskTabs state={state} initialTab={preset ? 'records' : initialTab} />
            </fieldset>
            {state.detailLogID && detail.isError ? <p role="alert">{t('records.logError')}</p> : null}
            {state.detailLogID && detail.data ? <LogCard log={detail.data} detailOnly detailOpen
                onDetailOpenChange={(_, open) => { if (!open) state.setDetailLogID(undefined); }} /> : null}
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
