'use client';

import { ChevronRight, Plus } from 'lucide-react';
import { useLocale } from 'next-intl';
import { blankRequestAuditRule } from '@/api/endpoints/request-audit';
import { Switch } from '@/components/ui/switch';
import { HelpTip, Pill, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { Card } from './risk-fields';
import { RULE_PRESET_PACKS, mergePresetPack, missingRulesForPack, normalizePresetLocale, type PresetLocale, type PresetPackId } from './rule-presets';

import type { useRiskAuditPage } from './use-risk-audit-page';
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
        done: '已全部导入 ✓',
        add: (n) => `一键导入（+${n} 条）`,
        emptyAction: (n) => `一键导入推荐安全包（${n} 条）`,
        saved: (n) => `已导入 ${n} 条预设规则`,
    },
    zh_hant: {
        title: '開源預設規則包',
        hint: '內建 OWASP / Llama Guard 判斷與本地字面詞條，一鍵補齊缺失規則。',
        count: (n) => `（${n} 條規則）`,
        done: '已全部匯入 ✓',
        add: (n) => `一鍵匯入（+${n} 條）`,
        emptyAction: (n) => `一鍵匯入推薦安全包（${n} 條）`,
        saved: (n) => `已匯入 ${n} 條預設規則`,
    },
    en: {
        title: 'Open-source rule packs',
        hint: 'OWASP / Llama Guard judgments plus local literal phrases; adds only the rules you are missing.',
        count: (n) => ` (${n} rules)`,
        done: 'All imported ✓',
        add: (n) => `Import (+${n})`,
        emptyAction: (n) => `Import the recommended pack (${n} rules)`,
        saved: (n) => `Imported ${n} preset rules`,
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

/** 关键词（本地字面词条）：桌面一行、手机最多两行，长词不撑宽卡片。 */
function RuleKeywords({ rule, className }: { rule: RiskAuditState['draft']['rules'][number]; className?: string }) {
    const keywords = rule.literals ?? [];
    if (keywords.length === 0) return <span className={cn('text-xs text-muted-foreground', className)}>—</span>;
    return (
        <span className={cn('min-w-0 break-words text-xs leading-5 text-muted-foreground', className)} title={keywords.join(' · ')}>
            {keywords.join(' · ')}
        </span>
    );
}

// ④ 审查规则：同一份数据两种排版——桌面 6 列表格（自己的横滚容器，无巨表 min-width），手机卡片。
// 每行/每张卡都展示：规则名 + AI 语义（判断指令）+ 关键词（本地字面词条）+ 动作（拦截/只警告）
// + 阈值 + 启停开关 + 编辑入口；点行/卡打开同一条规则（行为与旧表格一致）。
export function renderRiskRules(state: RiskAuditState) {
    const { t, draft, setEditing, toggleRule, enabledRules } = state;
    const edit = (rule: RiskAuditState['draft']['rules'][number]) => setEditing({ mode: 'edit', rule });
    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card
                title={t('rules.title')}
                desc={t('rules.desc')}
                actions={(
                    <div className="flex min-w-0 max-w-full items-center gap-2">
                        <button type="button" className={cn(btnPrimary, 'h-8 min-w-0 max-w-full')} onClick={() => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1, draft.threshold) })}>
                            <Plus className="size-4 shrink-0" />
                            <span className="min-w-0 truncate">{t('rules.new')}</span>
                        </button>
                    </div>
                )}
                footer={(
                    <>
                        <span className="min-w-0 max-w-full break-words">{t('rules.footer', { n: draft.rules.length, on: enabledRules })}</span>
                        <span className="ml-auto flex min-w-0 max-w-full items-center gap-1">
                            <span className="min-w-0 break-words">{t('rules.footerHint')}</span>
                            <HelpTip content={t('rules.footerTip')} align="end" />
                        </span>
                    </>
                )}
            >
                <RulePresetStrip state={state} />

                {/* 桌面（md+）：表格横向滑自己的（relative + overflow-x-auto 供定位内容）；不设巨表 min-width。 */}
                <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto md:block">
                    <table className="w-full text-sm">
                        <thead>
                            <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-6">{t('rules.colRule')}</th>
                                <th className="w-[180px] px-2 py-2 font-medium">{t('rules.colKeywords')}</th>
                                <th className="w-[88px] px-2 py-2 font-medium">{t('rules.colAction')}</th>
                                <th className="w-[80px] px-2 py-2 font-medium">{t('rules.colThreshold')}</th>
                                <th className="w-[72px] px-2 py-2 font-medium">{t('rules.colEnabled')}</th>
                                <th className="w-[56px] py-2 pl-2 pr-4 font-medium sm:pr-6"><span className="sr-only">{t('rules.colEdit')}</span></th>
                            </tr>
                        </thead>
                        <tbody>
                            {draft.rules.length === 0 ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-8 text-center text-sm text-muted-foreground sm:px-6">
                                        {t('rules.empty')}
                                        <PresetEmptyAction state={state} />
                                    </td>
                                </tr>
                            ) : draft.rules.map((rule) => (
                                <tr
                                    key={rule.id}
                                    tabIndex={0}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    onClick={() => edit(rule)}
                                    onKeyDown={(event) => {
                                        if (event.key === 'Enter' || event.key === ' ') {
                                            event.preventDefault();
                                            edit(rule);
                                        }
                                    }}
                                    className="cursor-pointer border-b border-border/50 align-top transition-colors last:border-b-0 hover:bg-muted/40 focus-visible:bg-muted/40 focus-visible:outline-none"
                                >
                                    <td className="max-w-0 py-4 pl-4 pr-2 sm:pl-6">
                                        <div className="truncate text-sm font-semibold leading-5">{rule.name || rule.id}</div>
                                        {rule.instructions ? (
                                            <div className="line-clamp-2 break-words text-xs leading-5 text-muted-foreground" title={rule.instructions}>{rule.instructions}</div>
                                        ) : null}
                                    </td>
                                    <td className="max-w-0 px-2 py-4"><RuleKeywords rule={rule} className="line-clamp-2" /></td>
                                    <td className="px-2 py-4">
                                        <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                    </td>
                                    <td className="px-2 py-4 text-sm leading-5 tabular-nums">{rule.threshold.toFixed(2)}</td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <Switch
                                            checked={rule.enabled}
                                            onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                            aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                        />
                                    </td>
                                    <td className="py-4 pl-2 pr-4 sm:pr-6" onClick={(event) => event.stopPropagation()}>
                                        <button
                                            type="button"
                                            onClick={() => edit(rule)}
                                            aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                            data-compact="true"
                                            className="inline-flex size-8 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:size-11"
                                        >
                                            <ChevronRight className="size-4" />
                                        </button>
                                    </td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>

                {/* 手机（<md）：同一份数据的卡片，长文本换行不撑宽，开关/编辑各自 44px 热区。 */}
                <ul className="divide-y divide-border/50 md:hidden">
                    {draft.rules.length === 0 ? (
                        <li className="px-4 py-8 text-center text-sm text-muted-foreground">
                            {t('rules.empty')}
                            <PresetEmptyAction state={state} />
                        </li>
                    ) : draft.rules.map((rule) => (
                        <li key={rule.id} className="flex min-w-0 max-w-full flex-col gap-2 px-4 py-4">
                            <div className="flex min-w-0 max-w-full items-start gap-2">
                                <button
                                    type="button"
                                    onClick={() => edit(rule)}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    className="min-w-0 flex-1 text-left"
                                >
                                    <span className="block truncate text-sm font-semibold leading-5">{rule.name || rule.id}</span>
                                    {rule.instructions ? (
                                        <span className="mt-1 line-clamp-2 break-words text-xs leading-5 text-muted-foreground">{rule.instructions}</span>
                                    ) : null}
                                </button>
                                <Switch
                                    checked={rule.enabled}
                                    onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                    aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                />
                            </div>
                            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                                <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                <span className="text-xs leading-5 tabular-nums text-muted-foreground">{t('rules.colThreshold')} {rule.threshold.toFixed(2)}</span>
                            </div>
                            <div className="flex min-w-0 max-w-full items-start gap-2">
                                <span className="shrink-0 text-[11px] leading-5 text-muted-foreground">{t('rules.colKeywords')}</span>
                                <RuleKeywords rule={rule} className="min-w-0 flex-1" />
                            </div>
                        </li>
                    ))}
                </ul>
            </Card>
        </div>
    );
}

// 预设包是规则的「来源」，所以放在规则卡里（卡片头之后）：桌面三等分一列一个包，手机竖排；
// 每包显示本地化标题 + 来源 + 规则数，按钮只补缺失的 ID，已全导入的显示浅绿实底并禁用。
function RulePresetStrip({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(useLocale());
    const copy = PRESET_COPY[locale];
    const pending = state.setSetting.isPending;
    return (
        <div className="border-b border-border/60 px-4 py-4 sm:px-6">
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <h4 className="shrink-0 text-xs font-semibold leading-5">{copy.title}</h4>
                <span className="min-w-0 flex-1 break-words text-xs leading-5 text-muted-foreground">{copy.hint}</span>
            </div>
            <ul className="mt-2 grid min-w-0 max-w-full grid-cols-1 gap-2 md:grid-cols-3">
                {RULE_PRESET_PACKS.map((pack) => {
                    const missing = missingRulesForPack(pack.id, state.draft.rules, locale);
                    const done = missing.length === 0;
                    return (
                        <li key={pack.id} className="flex min-w-0 max-w-full flex-col gap-2 rounded-2xl border border-border/70 bg-muted/20 px-4 py-2">
                            <div className="min-w-0 break-words text-xs font-semibold leading-5">{pack.title[locale]}</div>
                            <div className="min-w-0 break-words text-[11px] leading-5 text-muted-foreground">{pack.source}{copy.count(pack.rules.length)}</div>
                            <button
                                type="button"
                                disabled={done || pending}
                                onClick={() => applyPresetPack(state, pack.id, locale, copy)}
                                className={cn(
                                    'mt-auto inline-flex min-h-11 min-w-0 items-center justify-center rounded-xl px-2 text-xs font-medium',
                                    done ? 'bg-primary/10 text-primary' : cn(btnPrimary, 'w-full justify-center'),
                                )}
                            >
                                <span className="min-w-0 truncate">{done ? copy.done : copy.add(missing.length)}</span>
                            </button>
                        </li>
                    );
                })}
            </ul>
        </div>
    );
}

/** 空规则时的直达入口：直接补推荐包（gateway_essential），不用先滚到上面的条带。 */
function PresetEmptyAction({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(useLocale());
    const copy = PRESET_COPY[locale];
    const count = RULE_PRESET_PACKS.find((pack) => pack.recommended)?.rules.length ?? 0;
    return (
        <button
            type="button"
            disabled={state.setSetting.isPending}
            onClick={() => applyPresetPack(state, 'gateway_essential', locale, copy)}
            className={cn(btnPrimary, 'mx-auto mt-2 min-h-11 max-w-full justify-center')}
        >
            <span className="min-w-0 truncate">{copy.emptyAction(count)}</span>
        </button>
    );
}
