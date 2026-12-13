'use client';

import { Pencil, Plus } from 'lucide-react';
import { blankRequestAuditRule, type RequestAuditRule } from '@/api/endpoints/request-audit';
import { Switch } from '@/components/ui/switch';
import { btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { INTENT_ROW, IntentActions } from '../../ui/intent-actions';
import { Card } from './risk-fields';
import { PresetEmptyAction, RuleActionToggle, RulePresetStrip, RuleThresholdQuick } from './risk-rule-controls';
import { normalizePresetLocale } from './rule-presets';
import { presetRuleSummary } from './rule-summaries';
import type { useRiskAuditPage } from './use-risk-audit-page';

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;
type Translate = RiskAuditState['t'];

const COPY = {
    zh_hans: '决策与请求前规则',
    zh_hant: '決策與請求前規則',
    en: 'Decision and pre-request rules',
};

/** 判断指令：预设规则优先显示白话摘要（说清检测什么），自定义规则显示自己的说明；都没有就整块不占位。 */
function RuleDescription({ rule, locale }: { rule: RequestAuditRule; locale: string }) {
    const text = presetRuleSummary(rule.id, locale) ?? rule.instructions;
    if (!text) return null;
    return <span className="block line-clamp-1 break-words text-xs leading-5 text-muted-foreground" title={rule.instructions || text}>{text}</span>;
}

/** 关键词（本地字面词条）：桌面列没有词条时仍显示「—」；手机端整行只在真有词条时才渲染。 */
function RuleKeywords({ rule, className }: { rule: RequestAuditRule; className?: string }) {
    const keywords = rule.literals ?? [];
    if (keywords.length === 0) return <span className={cn('text-xs text-muted-foreground', className)}>—</span>;
    return (
        <span className={cn('min-w-0 break-words text-xs leading-5 text-muted-foreground', className)} title={keywords.join(' · ')}>
            {keywords.join(' · ')}
        </span>
    );
}

/** 行内编辑入口：挡掉冒泡（点它只开弹窗，不连带触发整行点击）。 */
function RuleEditButton({ t, rule, onEdit, className }: { t: Translate; rule: RequestAuditRule; onEdit: () => void; className?: string }) {
    return (
        <button
            type="button"
            onClick={(event) => {
                event.stopPropagation();
                onEdit();
            }}
            aria-label={t('rules.editRule', { name: rule.name || rule.id })}
            className={cn(btn, 'h-8 gap-1 px-2 text-xs max-sm:min-h-11', className)}
        >
            <Pencil className="size-4 shrink-0" aria-hidden="true" />
            <span>{t('rules.colEdit')}</span>
        </button>
    );
}

// ④ 审查规则：同一份数据两种排版——桌面表格（lg 起，自己的横滚容器，无巨表 min-width），手机卡片。
// 每行/每张卡都展示：规则名 + 判断指令（预设规则显示白话摘要）+ 关键词（本地字面词条）
// + 动作/阈值/启停三颗行内快调（轻点即改即存，不用开弹窗）+ 编辑入口；
// 点行/卡仍打开同一条规则的弹窗（行为与旧表格一致），行内控件自己 stopPropagation。
export function renderRiskRules(state: RiskAuditState) {
    const { t, draft, setEditing, toggleRule, enabledRules, locale } = state;
    const edit = (rule: RequestAuditRule) => setEditing({ mode: 'edit', rule });
    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card
                title={COPY[normalizePresetLocale(locale)]}
                actions={(
                    <div className="flex min-w-0 max-w-full items-center gap-2">
                        <button type="button" className={cn(btnPrimary, 'h-8 min-w-0 max-w-full active:scale-[0.97] motion-reduce:active:scale-100')} onClick={() => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1, draft.threshold) })}>
                            <Plus className="size-4 shrink-0" />
                            <span className="min-w-0 truncate">{t('rules.new')}</span>
                        </button>
                    </div>
                )}
                footer={(
                    <span className="min-w-0 max-w-full break-words">{t('rules.footer', { n: draft.rules.length, on: enabledRules })}</span>
                )}
            >
                <RulePresetStrip state={state} />

                {/* 桌面（lg+）：表格横向滑自己的（relative + overflow-x-auto 供定位内容）；不设巨表 min-width。 */}
                <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto lg:block">
                    <table className="w-full text-sm">
                        <thead>
                            <tr className="border-b border-hairline text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-6">{t('rules.colRule')}</th>
                                <th className="w-[160px] px-2 py-2 font-medium">{t('rules.colKeywords')}</th>
                                <th className="w-[112px] px-2 py-2 font-medium">{t('rules.colAction')}</th>
                                <th className="w-44 whitespace-nowrap px-2 py-2 font-medium">{t('rules.colThreshold')}</th>
                                <th className="w-[72px] px-2 py-2 font-medium">{t('rules.colEnabled')}</th>
                                <th className="w-[96px] py-2 pl-2 pr-4 font-medium sm:pr-6"><span className="sr-only">{t('rules.colEdit')}</span></th>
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
                                        // 行内按钮自己收键盘事件：在开关/胶囊上敲回车不能顺带弹出编辑窗。
                                        if (event.target !== event.currentTarget) return;
                                        if (event.key === 'Enter' || event.key === ' ') {
                                            event.preventDefault();
                                            edit(rule);
                                        }
                                    }}
                                    className={cn(INTENT_ROW, 'cursor-pointer border-b border-hairline align-top transition-colors last:border-b-0 hover:bg-surface-region focus-visible:bg-surface-region focus-visible:outline-none')}
                                >
                                    <td className="max-w-0 py-4 pl-4 pr-2 sm:pl-6">
                                        <div className="truncate text-sm font-semibold leading-5">{rule.name || rule.id}</div>
                                        <RuleDescription rule={rule} locale={locale} />
                                    </td>
                                    <td className="max-w-0 px-2 py-4"><RuleKeywords rule={rule} className="line-clamp-2" /></td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <RuleActionToggle state={state} rule={rule} />
                                    </td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <RuleThresholdQuick state={state} rule={rule} />
                                    </td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <Switch
                                            checked={rule.enabled}
                                            onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                            aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                        />
                                    </td>
                                    <td className="py-4 pl-2 pr-4 sm:pr-6" onClick={(event) => event.stopPropagation()}>
                                        <IntentActions>
                                            <RuleEditButton t={t} rule={rule} onEdit={() => edit(rule)} />
                                        </IntentActions>
                                    </td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>

                {/* 手机（<lg）：同一份数据的卡片，长文本换行不撑宽，快调/编辑各自 44px 热区。 */}
                <ul className="space-y-2 lg:hidden">
                    {draft.rules.length === 0 ? (
                        <li className="px-4 py-8 text-center text-sm text-muted-foreground">
                            {t('rules.empty')}
                            <PresetEmptyAction state={state} />
                        </li>
                    ) : draft.rules.map((rule) => (
                        <li key={rule.id} className={cn(INTENT_ROW, 'flex min-w-0 max-w-full flex-col gap-2 px-4 py-4')}>
                            <div className="flex min-w-0 max-w-full items-start gap-2">
                                <button
                                    type="button"
                                    onClick={() => edit(rule)}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    className="min-w-0 flex-1 text-left"
                                >
                                    <span className="block truncate text-sm font-semibold leading-5">{rule.name || rule.id}</span>
                                    <RuleDescription rule={rule} locale={locale} />
                                </button>
                                <Switch
                                    checked={rule.enabled}
                                    onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                    aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                />
                            </div>
                            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                                <RuleActionToggle state={state} rule={rule} />
                                <RuleThresholdQuick state={state} rule={rule} />
                                <IntentActions className="ml-auto">
                                    <RuleEditButton t={t} rule={rule} onEdit={() => edit(rule)} />
                                </IntentActions>
                            </div>
                            {(rule.literals ?? []).length > 0 ? (
                                <div className="flex min-w-0 max-w-full items-start gap-2">
                                    <span className="shrink-0 text-[11px] leading-5 text-muted-foreground">{t('rules.colKeywords')}</span>
                                    <RuleKeywords rule={rule} className="min-w-0 flex-1" />
                                </div>
                            ) : null}
                        </li>
                    ))}
                </ul>
            </Card>
        </div>
    );
}
