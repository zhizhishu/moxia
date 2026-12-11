'use client';

import { ArrowLeftRight } from 'lucide-react';
import type { RequestAuditRule } from '@/api/endpoints/request-audit';
import { btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { Disclosure } from './risk-fields';
import { RULE_PRESET_PACKS, mergePresetPack, missingRulesForPack, normalizePresetLocale, type PresetLocale, type PresetPackId } from './rule-presets';
import type { useRiskAuditPage } from './use-risk-audit-page';

// 规则卡的行内快调 + 预设包条带：全部是无 hook 的纯组件（renderRiskRules 被当普通函数调用，
// 在它自己的函数体里不能出现任何 hook；语言一律取 state.locale）。

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

// 预设包条带的文案跟 locale 走：语言包里还没有这组键，条带自带三语（不动语言包）。
type PresetCopy = {
    title: string;
    hint: string;
    count: (n: number) => string;
    done: string;
    add: (n: number) => string;
    emptyAction: (n: number) => string;
    saved: (n: number) => string;
};

const PRESET_COPY: Record<PresetLocale, PresetCopy> = {
    zh_hans: {
        title: '开源预设规则包',
        hint: '内置 OWASP / Llama Guard 判断与本地字面词条，一键补齐缺失规则。',
        count: (n) => `（${n} 条规则）`,
        done: '已全部导入',
        add: (n) => `一键导入（+${n} 条）`,
        emptyAction: (n) => `一键导入推荐安全包（${n} 条）`,
        saved: (n) => `已导入 ${n} 条预设规则`,
    },
    zh_hant: {
        title: '開源預設規則包',
        hint: '內建 OWASP / Llama Guard 判斷與本地字面詞條，一鍵補齊缺失規則。',
        count: (n) => `（${n} 條規則）`,
        done: '已全部匯入',
        add: (n) => `一鍵匯入（+${n} 條）`,
        emptyAction: (n) => `一鍵匯入推薦安全包（${n} 條）`,
        saved: (n) => `已匯入 ${n} 條預設規則`,
    },
    en: {
        title: 'Open-source rule packs',
        hint: 'OWASP / Llama Guard judgments plus local literal phrases; adds only the rules you are missing.',
        count: (n) => ` (${n} rules)`,
        done: 'All imported',
        add: (n) => `Import (+${n})`,
        emptyAction: (n) => `Import the recommended pack (${n} rules)`,
        saved: (n) => `Imported ${n} preset rules`,
    },
};

// 行内控件的提示与度量文案（同样自带三语）：轻点即改即存，用 title 把「会发生什么」说清。
type ControlCopy = {
    switchTo: (label: string) => string;
    local: string;
    localTip: string;
    thresholdTip: (value: string) => string;
    packsInstalled: (done: number, total: number) => string;
};

const CONTROL_COPY: Record<PresetLocale, ControlCopy> = {
    zh_hans: {
        switchTo: (label) => `点击切换为「${label}」并立即保存`,
        local: '本地词条',
        localTip: '纯本地字面匹配，不经模型打分，阈值不生效',
        thresholdTip: (value) => `点击把阈值设为 ${value} 并立即保存`,
        packsInstalled: (done, total) => `已装 ${done}/${total} 包`,
    },
    zh_hant: {
        switchTo: (label) => `點擊切換為「${label}」並立即儲存`,
        local: '本地詞條',
        localTip: '純本地字面比對，不經模型評分，閾值不生效',
        thresholdTip: (value) => `點擊把閾值設為 ${value} 並立即儲存`,
        packsInstalled: (done, total) => `已裝 ${done}/${total} 包`,
    },
    en: {
        switchTo: (label) => `Click to switch to "${label}" and save`,
        local: 'Local',
        localTip: 'Literal match only — no model scoring, threshold unused',
        thresholdTip: (value) => `Set threshold to ${value} and save`,
        packsInstalled: (done, total) => `${done}/${total} packs installed`,
    },
};

/** 页面以后若在 state 上提供 applyPresetPack（带自己的保存/提示），优先用它；没有就按本文件口径合并保存。 */
type PresetApplyState = RiskAuditState & { applyPresetPack?: (packId: PresetPackId, locale?: string) => void };

/** 导入一个预设包：只追加缺失 ID，走页面既有的 saveConfig 闸门（半填/无方法仍会被拦下并提示）。 */
function applyPresetPack(state: RiskAuditState, packId: PresetPackId, locale: PresetLocale, copy: PresetCopy): void {
    const extended = state as PresetApplyState;
    if (typeof extended.applyPresetPack === 'function') {
        extended.applyPresetPack(packId, locale);
        return;
    }
    const merged = mergePresetPack(state.draft.rules, packId, locale);
    if (merged.added === 0) return;
    state.saveConfig({ ...state.draft, rules: merged.rules }, copy.saved(merged.added));
}

const QUICK_THRESHOLDS = [0.7, 0.8, 0.9];

/** 阈值相等判定：0.8 这类小数不能靠 ===（存储/回传过一遍浮点）。 */
const sameThreshold = (a: number, b: number) => Math.abs(a - b) < 1e-6;

/** 动作快调：拦截 ⇄ 只警告，点一下立刻保存（提示里写明会切成什么）。 */
export function RuleActionToggle({ state, rule }: { state: RiskAuditState; rule: RequestAuditRule }) {
    const t = state.t;
    const copy = CONTROL_COPY[normalizePresetLocale(state.locale)];
    const warn = rule.action === 'warn';
    const label = warn ? t('rules.warn') : t('rules.block');
    const hint = copy.switchTo(warn ? t('rules.block') : t('rules.warn'));
    return (
        <button
            type="button"
            title={hint}
            aria-label={`${rule.name || rule.id} · ${label} · ${hint}`}
            disabled={Boolean(state.setSetting?.isPending)}
            onClick={(event) => {
                event.stopPropagation();
                state.patchRule(rule, { action: warn ? 'block' : 'warn' });
            }}
            className={cn('inline-flex h-7 min-w-0 max-w-full items-center gap-1 rounded-full px-2 text-xs font-medium whitespace-nowrap transition-[color,background-color,transform] duration-150 active:scale-[0.97] motion-reduce:active:scale-100 disabled:opacity-50 max-sm:min-h-11', warn ? 'bg-amber-500/15 text-amber-700 hover:bg-amber-500/25 dark:text-amber-400' : 'bg-destructive/10 text-destructive hover:bg-destructive/20')}
        >
            <span className="min-w-0 truncate">{label}</span>
            <ArrowLeftRight className="size-3 shrink-0 opacity-70" aria-hidden="true" />
        </button>
    );
}

/** 阈值快调：0.70 / 0.80 / 0.90 三档，现用自定义值时也并进列表并高亮；纯本地规则没有阈值可言。 */
export function RuleThresholdQuick({ state, rule }: { state: RiskAuditState; rule: RequestAuditRule }) {
    const t = state.t;
    const copy = CONTROL_COPY[normalizePresetLocale(state.locale)];
    if ((rule.instructions ?? '').trim() === '') {
        return (
            <span title={copy.localTip} className="inline-flex h-7 items-center whitespace-nowrap rounded-full bg-muted px-2 text-[11px] font-medium text-muted-foreground">{copy.local}</span>
        );
    }
    const pending = Boolean(state.setSetting?.isPending);
    const keepCustom = rule.threshold > 0 && !QUICK_THRESHOLDS.some((value) => sameThreshold(value, rule.threshold));
    const values = keepCustom ? [...QUICK_THRESHOLDS, rule.threshold].sort((a, b) => a - b) : QUICK_THRESHOLDS;
    return (
        <div role="group" aria-label={`${t('rules.colThreshold')} · ${rule.name || rule.id}`} className="flex shrink-0 flex-nowrap items-center gap-1">
            {values.map((value) => {
                const active = sameThreshold(value, rule.threshold);
                return (
                    <button
                        key={value}
                        type="button"
                        aria-pressed={active}
                        title={copy.thresholdTip(value.toFixed(2))}
                        disabled={pending}
                        onClick={(event) => {
                            event.stopPropagation();
                            if (!active) state.patchRule(rule, { threshold: value });
                        }}
                        className={cn('inline-flex h-7 items-center justify-center rounded-full border px-2 text-[11px] tabular-nums transition-[color,background-color,border-color,transform] duration-150 active:scale-[0.97] motion-reduce:active:scale-100 disabled:opacity-50 max-sm:min-h-11 max-sm:min-w-11', active ? 'border-primary/50 bg-primary/15 font-semibold text-primary' : 'border-raised-border bg-raised text-muted-foreground shadow-raised hover:text-foreground')}
                    >
                        {value.toFixed(2)}
                    </button>
                );
            })}
        </div>
    );
}

/** 预设包条带：卡片次级区块，默认按需展开（规则为空时直接展开），已全导入的包显示浅绿实底并禁用。 */
export function RulePresetStrip({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(state.locale);
    const copy = PRESET_COPY[locale];
    const controls = CONTROL_COPY[locale];
    const pending = Boolean(state.setSetting?.isPending);
    const done = RULE_PRESET_PACKS.filter((pack) => missingRulesForPack(pack.id, state.draft.rules, locale).length === 0).length;
    return (
        <div className="px-4 py-4 sm:px-6">
            <Disclosure title={copy.title} summary={controls.packsInstalled(done, RULE_PRESET_PACKS.length)} defaultOpen={state.draft.rules.length === 0}>
                <p className="min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">{copy.hint}</p>
                <ul className="mt-2 grid min-w-0 max-w-full grid-cols-1 gap-2 md:grid-cols-3">
                    {RULE_PRESET_PACKS.map((pack) => {
                        const missing = missingRulesForPack(pack.id, state.draft.rules, locale);
                        const installed = missing.length === 0;
                        return (
                            <li key={pack.id} className="flex min-w-0 max-w-full flex-col gap-2 rounded-2xl bg-raised p-4 shadow-raised">
                                <div className="min-w-0 break-words text-xs font-semibold leading-5">{pack.title[locale]}</div>
                                <div className="min-w-0 break-words text-[11px] leading-5 text-muted-foreground">{pack.source}{copy.count(pack.rules.length)}</div>
                                <button
                                    type="button"
                                    disabled={installed || pending}
                                    onClick={() => applyPresetPack(state, pack.id, locale, copy)}
                                    className={cn(
                                        'mt-auto inline-flex min-h-11 min-w-0 items-center justify-center rounded-xl px-2 text-xs font-medium',
                                        installed ? 'bg-primary/10 text-primary' : cn(btnPrimary, 'w-full justify-center'),
                                    )}
                                >
                                    <span className="min-w-0 truncate">{installed ? copy.done : copy.add(missing.length)}</span>
                                </button>
                            </li>
                        );
                    })}
                </ul>
            </Disclosure>
        </div>
    );
}

/** 空规则时的直达入口：直接补推荐包（gateway_essential），不用先滚到上面的条带。 */
export function PresetEmptyAction({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(state.locale);
    const copy = PRESET_COPY[locale];
    const count = RULE_PRESET_PACKS.find((pack) => pack.recommended)?.rules.length ?? 0;
    return (
        <button
            type="button"
            disabled={Boolean(state.setSetting?.isPending)}
            onClick={() => applyPresetPack(state, 'gateway_essential', locale, copy)}
            className={cn(btnPrimary, 'mx-auto mt-2 min-h-11 max-w-full justify-center')}
        >
            <span className="min-w-0 truncate">{copy.emptyAction(count)}</span>
        </button>
    );
}
