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
    intro: string;
    scopeLabel: string;
    scopeGlobal: string;
    scopeChannels: string;
    engineLabel: string;
    engineDecisions: string;
    engineOpenAI: string;
    engineLocal: string;
    engineNone: string;
    auto: string;
    presetLabel: string;
    presetKept: string;
    savedLive: string;
    savedDraft: string;
    blocked: string;
    action: string;
    dismiss: string;
};

// 卡片的文案跟 locale 走：next-intl 语言包里还没有这组键，卡片自己带三语（不动语言包）。
const COPY: Record<PresetLocale, QuickStartCopy> = {
    zh_hans: {
        title: '推荐审查配置，一步到位',
        intro: '按现有渠道自动选齐审查方法并补齐开源规则，保存后立即生效。',
        scopeLabel: '范围', scopeGlobal: '全站生效', scopeChannels: '沿用指定渠道',
        engineLabel: '审查方法', engineDecisions: '决策模型', engineOpenAI: 'OpenAI 审查', engineLocal: '本地词条（不发请求）', engineNone: '没有可用渠道',
        auto: '自动识别', presetLabel: '规则包', presetKept: '保留现有规则',
        savedLive: '线上已有生效配置；确认后会用推荐方案覆盖草稿并保存。',
        savedDraft: '当前没有生效的审查；确认后保存一份能直接跑的推荐配置。',
        blocked: '暂无可用的审查渠道或本地规则：先给决策/审核渠道填好模型。',
        action: '一键开启推荐审查',
        dismiss: '暂时不用',
    },
    zh_hant: {
        title: '推薦審查設定，一步到位',
        intro: '依現有渠道自動選齊審查方法並補齊開源規則，儲存後立即生效。',
        scopeLabel: '範圍', scopeGlobal: '全站生效', scopeChannels: '沿用指定渠道',
        engineLabel: '審查方法', engineDecisions: '決策模型', engineOpenAI: 'OpenAI 審查', engineLocal: '本地詞條（不發請求）', engineNone: '沒有可用渠道',
        auto: '自動識別', presetLabel: '規則包', presetKept: '保留現有規則',
        savedLive: '線上已有生效設定；確認後會用推薦方案覆蓋草稿並儲存。',
        savedDraft: '目前沒有生效的審查；確認後儲存一份能直接跑的推薦設定。',
        blocked: '暫無可用的審查渠道或本地規則：先為決策/審核渠道填好模型。',
        action: '一鍵開啟推薦審查',
        dismiss: '暫時不用',
    },
    en: {
        title: 'A recommended audit setup in one click',
        intro: 'Uses the channels you already have, fills in the open-source rule packs, and saves a config that works right away.',
        scopeLabel: 'Scope', scopeGlobal: 'All traffic', scopeChannels: 'Current channel scope',
        engineLabel: 'Audit method', engineDecisions: 'Decisions model', engineOpenAI: 'OpenAI moderation', engineLocal: 'Local literals (no call)', engineNone: 'No usable channel',
        auto: 'auto-detected', presetLabel: 'Rule pack', presetKept: 'Keep existing rules',
        savedLive: 'A working config is already live; confirming replaces the draft with this recommendation and saves it.',
        savedDraft: 'Nothing is auditing right now; confirming saves a runnable recommended config.',
        blocked: 'No usable audit channel or local rule yet: give the decisions/moderation channel a model first.',
        action: 'Enable recommended audit',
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
    if (requestAuditEffective(state.draft) || dismissed) return null;

    const plan = buildQuickStartConfig(state.draft, state.channels, locale);
    const pending = state.setSetting.isPending;
    const pack = plan.packId ? RULE_PRESET_PACKS.find((item) => item.id === plan.packId) : undefined;
    const decisions = plan.decisionsChannel;
    const openai = plan.openaiChannel;
    const hasLocalLiteral = plan.nextConfig.rules.some((rule) => rule.enabled && (rule.literals ?? []).some((literal) => literal.trim() !== ''));
    const engine = decisions
        ? `${copy.engineDecisions} #${decisions.id} ${decisions.name} · ${decisions.model}${decisions.autoPicked ? ` · ${copy.auto}` : ''}`
        : openai
            ? `${copy.engineOpenAI} #${openai.id} ${openai.name} · ${openai.model}${openai.autoPicked ? ` · ${copy.auto}` : ''}`
            : hasLocalLiteral ? copy.engineLocal : copy.engineNone;
    const badges = [
        { label: copy.scopeLabel, detail: plan.nextConfig.scope === 'global' ? copy.scopeGlobal : copy.scopeChannels },
        { label: copy.engineLabel, detail: engine },
        { label: copy.presetLabel, detail: pack ? `${pack.title[locale]} · +${plan.addedRuleCount}` : copy.presetKept },
    ];
    const note = requestAuditEffective(state.config) ? copy.savedLive : copy.savedDraft;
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
        <section aria-label={copy.title} className="rounded-3xl border border-primary/30 bg-primary/[0.04] px-4 py-4 sm:px-6">
            <div className="flex min-w-0 max-w-full flex-wrap items-start gap-2">
                <div className="min-w-0 flex-1">
                    <h3 className="min-w-0 break-words text-sm font-semibold leading-5">{copy.title}</h3>
                    <p className="mt-2 min-w-0 break-words text-xs leading-5 text-muted-foreground">{copy.intro}</p>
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
            <dl className="mt-4 grid min-w-0 max-w-full grid-cols-1 gap-2 sm:grid-cols-3">
                {badges.map((badge) => (
                    <div key={badge.label} className="min-w-0 max-w-full rounded-2xl border border-primary/20 bg-background/60 px-4 py-2">
                        <dt className="text-[11px] leading-5 text-muted-foreground">{badge.label}</dt>
                        <dd className="min-w-0 break-words text-xs font-medium leading-5">{badge.detail}</dd>
                    </div>
                ))}
            </dl>
            <p className="mt-2 min-w-0 break-words text-[11px] leading-5 text-muted-foreground">{note}</p>
            {plan.canEnable ? null : (
                <p role="status" className="mt-2 min-w-0 break-words text-xs leading-5 text-muted-foreground">{copy.blocked}</p>
            )}
            <div className="mt-4 flex min-w-0 max-w-full flex-col gap-2 sm:flex-row sm:justify-end">
                <button
                    type="button"
                    onClick={() => state.saveConfig(plan.nextConfig)}
                    disabled={!plan.canEnable || pending}
                    className={cn(btnPrimary, 'min-h-11 w-full min-w-0 justify-center sm:w-auto')}
                >
                    <span className="min-w-0 truncate">{copy.action}</span>
                </button>
            </div>
        </section>
    );
}
