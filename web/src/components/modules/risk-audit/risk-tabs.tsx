'use client';

import { useState } from 'react';
import { requestAuditEffective } from '@/api/endpoints/request-audit';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { BlockResponseCard, blockResponseSummary } from './block-response-card';
import { ReplyGuardCard } from './reply-guard-card';
import { renderRiskCost } from './risk-cost';
import { Disclosure } from './risk-fields';
import { renderDecisionMethodCard, renderOpenAIMethodCard } from './risk-methods';
import { RiskQuickStart } from './risk-quickstart';
import { renderRiskRecords } from './risk-records';
import { renderRiskRules } from './risk-rules';
import { RiskScope } from './risk-scope';
import { normalizePresetLocale } from './rule-presets';
import { scopeExcludeTargets, scopeFullyExcluded, scopeRefs, scopeTargets } from './scope-draft';
import type { useRiskAuditPage } from './use-risk-audit-page';

const TABS = ['decisions', 'openai', 'reply', 'records'] as const;
export type RiskAuditTab = typeof TABS[number];
type Props = { state: ReturnType<typeof useRiskAuditPage>; initialTab?: RiskAuditTab };

const COPY = {
    zh_hans: {
        shared: '共用设置', title: '共用设置：生效范围与请求前拦截反馈', global: '全站',
        decisions: '决策模型', openai: 'OpenAI 审查', reply: '边生成边拦截', records: '记录与费用',
    },
    zh_hant: {
        shared: '共用設定', title: '共用設定：生效範圍與請求前攔截回饋', global: '全站',
        decisions: '決策模型', openai: 'OpenAI 審查', reply: '邊生成邊攔截', records: '記錄與費用',
    },
    en: {
        shared: 'Shared settings', title: 'Shared settings: scope and pre-request response', global: 'All',
        decisions: 'Decisions', openai: 'OpenAI', reply: 'Replies', records: 'Logs & cost',
    },
};

export function SharedAuditSettings({ state }: Props) {
    const { draft, locale, t } = state;
    const copy = COPY[normalizePresetLocale(locale)];
    const scope = draft.scope === 'global' ? copy.global : draft.scope === 'off'
        ? t('decision.scopeOff') : t('decision.scopeSelected', { n: scopeRefs(scopeTargets(draft)).length });
    const excluded = draft.scope === 'off' ? 0 : scopeRefs(scopeExcludeTargets(draft)).length;
    const preview = `${scope}${excluded ? ` −${excluded}` : ''} · ${blockResponseSummary(state)}`;
    return (
        <Disclosure
            title={<><span className="md:hidden">{copy.shared}</span><span className="hidden md:inline">{copy.title}</span></>}
            summary={<span title={preview}>{preview}</span>}
            defaultOpen={!requestAuditEffective(draft) || scopeFullyExcluded(draft)}
        >
            <div className="min-w-0 space-y-4">
                <RiskScope state={state} />
                <BlockResponseCard state={state} />
            </div>
        </Disclosure>
    );
}

export function RiskTabs({ state, initialTab }: Props) {
    const [tab, setTab] = useState<RiskAuditTab>(initialTab ?? 'decisions');
    const copy = COPY[normalizePresetLocale(state.locale)];
    return (
        <>
            <Seg<RiskAuditTab>
                glide
                value={tab}
                onChange={setTab}
                options={TABS.map((value) => ({ value, label: copy[value] }))}
                className="w-full min-w-0 overflow-x-hidden"
                itemClassName="min-w-0 whitespace-nowrap px-0 text-xs md:px-2 md:text-sm"
            />
            <div role="tabpanel" aria-label={copy[tab]} className="min-w-0 space-y-4">
                {tab === 'decisions' ? (
                    <>
                        <RiskQuickStart state={state} />
                        {renderDecisionMethodCard(state)}
                        {renderRiskRules(state)}
                    </>
                ) : null}
                {tab === 'openai' ? renderOpenAIMethodCard(state) : null}
                {/* 切换分段时保留输出规则编辑器里尚未提交的输入。 */}
                <div hidden={tab !== 'reply'}>
                    <ReplyGuardCard config={state.draft} onUpdate={state.saveConfig} disabled={state.setSetting.isPending} />
                </div>
                {tab === 'records' ? (
                    <>
                        {renderRiskCost(state, { defaultOpen: true })}
                        {renderRiskRecords(state)}
                    </>
                ) : null}
            </div>
        </>
    );
}
