'use client';

import { useEffect, useState } from 'react';
import { useLocale } from 'next-intl';
import { requestAuditEffective } from '@/api/endpoints/request-audit';
import { btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { RULE_PRESET_PACKS, buildQuickStartConfig, normalizePresetLocale, type PresetLocale } from './rule-presets';
import type { useRiskAuditPage } from './use-risk-audit-page';

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

type QuickStartCopy = {
    title: string;
    scopeLabel: string;
    scopeGlobal: string;
    scopeChannels: string;
    scopeTargets: string;
    engineLabel: string;
    engineDecisions: string;
    engineOpenAI: string;
    engineLocal: string;
    engineNone: string;
    auto: string;
    presetLabel: string;
    presetKept: string;
    savedLive: string;
    blocked: string;
    blockedTargets: string;
    action: string;
    dismiss: string;
};

// 卡片的文案跟 locale 走：next-intl 语言包里还没有这组键，卡片自己带三语（不动语言包）。
const COPY: Record<PresetLocale, QuickStartCopy> = {
    zh_hans: {
        title: '推荐配置',
        scopeLabel: '范围', scopeGlobal: '全站生效', scopeChannels: '沿用指定渠道', scopeTargets: '沿用指定范围及规则对象',
        engineLabel: '审查方法', engineDecisions: '决策模型', engineOpenAI: 'OpenAI 审查', engineLocal: '本地词条（不发请求）', engineNone: '没有可用渠道',
        auto: '自动识别', presetLabel: '规则包', presetKept: '保留现有规则',
        savedLive: '启用后将替换当前草稿。',
        blocked: '请先选好模型或启用一条本地规则。',
        blockedTargets: '请确认规则对象、排除范围及可用审查方法。',
        action: '用推荐配置开启审查',
        dismiss: '暂时不用',
    },
    zh_hant: {
        title: '推薦設定',
        scopeLabel: '範圍', scopeGlobal: '全站生效', scopeChannels: '沿用指定渠道', scopeTargets: '沿用指定範圍及規則對象',
        engineLabel: '審查方法', engineDecisions: '決策模型', engineOpenAI: 'OpenAI 審查', engineLocal: '本地詞條（不發請求）', engineNone: '沒有可用渠道',
        auto: '自動識別', presetLabel: '規則包', presetKept: '保留現有規則',
        savedLive: '啟用後將取代目前草稿。',
        blocked: '請先選好模型或啟用一條本地規則。',
        blockedTargets: '請確認規則對象、排除範圍及可用審查方法。',
        action: '用推薦設定開啟審查',
        dismiss: '暫時不用',
    },
    en: {
        title: 'Recommended setup',
        scopeLabel: 'Scope', scopeGlobal: 'All traffic', scopeChannels: 'Current channel scope', scopeTargets: 'Current scope and rule targets',
        engineLabel: 'Audit method', engineDecisions: 'Decisions model', engineOpenAI: 'OpenAI moderation', engineLocal: 'Local literals (no call)', engineNone: 'No usable channel',
        auto: 'auto-detected', presetLabel: 'Rule pack', presetKept: 'Keep existing rules',
        savedLive: 'Enabling this replaces your draft.',
        blocked: 'Choose a model or enable a local rule first.',
        blockedTargets: 'Check rule targets, exclusions and available audit methods.',
        action: 'Enable with these settings',
        dismiss: 'Not now',
    },
};

const QUICK_START_DISMISS_KEY = 'moxia.riskAudit.quickStartDismissed';

/** 同一标签页里的关闭标记：SSR / 隐私模式 / 存储被禁用一律当「没关」，不抛错。 */
function dismissedInSession(): boolean {
    if (typeof window === 'undefined') return false;
    try {
        return window.sessionStorage.getItem(QUICK_START_DISMISS_KEY) === '1';
    } catch {
        return false;
    }
}

/**
 * 推荐审查卡（只在草稿还没生效时出现）：读草稿/渠道现算一份 plan，点一下直接 saveConfig。
 * 关闭只记在 sessionStorage：本标签页内重挂载不再打扰，换标签页/重开会重新提示。
 * 由 risk-rules 挂载一次；renderRiskRules 是早退后的普通函数，所以 hooks 全在这张卡里。
 */
export function RiskQuickStart({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(useLocale());
    const copy = COPY[locale];
    // 关闭态先按「开着」渲染，挂载后再读存储：服务端与首帧一致，不产生 hydration 抖动。
    const [dismissed, setDismissed] = useState(false);
    useEffect(() => {
        if (dismissedInSession()) setDismissed(true);
    }, []);
    if (state.error || requestAuditEffective(state.draft) || dismissed) return null;

    const plan = buildQuickStartConfig(state.draft, state.channels, locale);
    const pending = state.setSetting.isPending;
    const pack = plan.packId ? RULE_PRESET_PACKS.find((item) => item.id === plan.packId) : undefined;
    const decisions = plan.decisionsChannel;
    const openai = plan.openaiChannel;
    const targeted = plan.nextConfig.rules.some((rule) => rule.targets !== undefined);
    const hasLocalLiteral = (!targeted || plan.canEnable) && plan.nextConfig.rules.some((rule) => rule.enabled && (rule.literals ?? []).some((literal) => literal.trim() !== ''));
    const engine = decisions
        ? `${copy.engineDecisions} #${decisions.id} ${decisions.name} · ${decisions.model}${decisions.autoPicked ? ` · ${copy.auto}` : ''}`
        : openai
            ? `${copy.engineOpenAI} #${openai.id} ${openai.name} · ${openai.model}${openai.autoPicked ? ` · ${copy.auto}` : ''}`
            : hasLocalLiteral ? copy.engineLocal : copy.engineNone;
    const badges = [
        { label: copy.scopeLabel, detail: plan.nextConfig.scope === 'global' ? copy.scopeGlobal : targeted ? copy.scopeTargets : copy.scopeChannels },
        { label: copy.engineLabel, detail: engine },
        { label: copy.presetLabel, detail: pack ? `${pack.title[locale]} · +${plan.addedRuleCount}` : copy.presetKept },
    ];
    const dismiss = () => {
        setDismissed(true);
        if (typeof window === 'undefined') return;
        try {
            window.sessionStorage.setItem(QUICK_START_DISMISS_KEY, '1');
        } catch {
            // 写不进去就只关这一次（隐私模式），不抛错。
        }
    };

    return (
        <section aria-label={copy.title} className="rounded-3xl bg-primary/[0.04] p-4 sm:p-6">
            <div className="flex min-w-0 max-w-full flex-wrap items-start gap-2">
                <div className="min-w-0 flex-1">
                    <h3 className="min-w-0 break-words text-sm font-semibold leading-5">{copy.title}</h3>
                </div>
                <button
                    type="button"
                    onClick={dismiss}
                    aria-label={copy.dismiss}
                    className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-xl px-2 text-xs font-medium text-muted-foreground transition-colors hover:bg-primary/10 hover:text-foreground"
                >
                    {copy.dismiss}
                </button>
            </div>
            <dl className="mt-4 grid min-w-0 max-w-full grid-cols-1 gap-4 sm:grid-cols-3">
                {badges.map((badge) => (
                    <div key={badge.label} className="min-w-0 max-w-full">
                        <dt className="text-[11px] leading-5 text-muted-foreground">{badge.label}</dt>
                        <dd className="min-w-0 break-words text-xs font-medium leading-5">{badge.detail}</dd>
                    </div>
                ))}
            </dl>
            {requestAuditEffective(state.config) ? (
                <p className="mt-4 min-w-0 break-words text-xs text-muted-foreground">{copy.savedLive}</p>
            ) : null}
            {plan.canEnable ? null : (
                <p role="status" className="mt-2 min-w-0 break-words text-xs leading-5 text-muted-foreground">{targeted ? copy.blockedTargets : copy.blocked}</p>
            )}
            <div className="mt-4 flex min-w-0 max-w-full flex-col gap-2 sm:flex-row sm:justify-end">
                <button
                    type="button"
                    onClick={() => { if (plan.canEnable && !pending) state.saveConfig(plan.nextConfig); }}
                    disabled={!plan.canEnable || pending}
                    className={cn(btnPrimary, 'min-h-11 w-full min-w-0 justify-center sm:w-auto')}
                >
                    <span className="min-w-0 truncate">{pending ? state.t('overview.stateSaving') : copy.action}</span>
                </button>
            </div>
        </section>
    );
}
