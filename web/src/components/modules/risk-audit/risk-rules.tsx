'use client';

import { ChevronRight, Plus } from 'lucide-react';
import { blankRequestAuditRule } from '@/api/endpoints/request-audit';
import { Switch } from '@/components/ui/switch';
import { HelpTip, Pill, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { Card } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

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
                                    <td colSpan={6} className="px-4 py-8 text-center text-sm text-muted-foreground sm:px-6">{t('rules.empty')}</td>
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
                        <li className="px-4 py-8 text-center text-sm text-muted-foreground">{t('rules.empty')}</li>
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
