'use client';

import { ChevronRight, Plus } from 'lucide-react';
import { blankRequestAuditRule } from '@/api/endpoints/request-audit';
import { Switch } from '@/components/ui/switch';
import { HelpTip, Pill, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { Card } from './risk-fields';

import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

export function renderRiskRules(state: RiskAuditState) {
    const { t, draft, setEditing, toggleRule, enabledRules } = state;
    return (<>
            {/* ③ 规则表 */}
            {/* 卡片容器在调用点封口（共享 Card 在 risk-fields.tsx，不改）。 */}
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
                {/* 表格外层：横向滑自己的（w-full max-w-full overflow-x-auto），列一个不删、宽度不外泄。 */}
                <div className="relative w-full min-w-0 max-w-full overflow-x-auto">
                    <table className="w-full min-w-[42rem] text-sm">
                        <thead>
                            <tr className="border-b border-border/60 text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-5">{t('rules.colRule')}</th>
                                <th className="w-[96px] px-2 py-2 font-medium">{t('rules.colAction')}</th>
                                <th className="w-[88px] px-2 py-2 font-medium">{t('rules.colThreshold')}</th>
                                <th className="w-[72px] px-2 py-2 font-medium">{t('rules.colEnabled')}</th>
                                <th className="w-[112px] px-2 py-2 text-right font-medium">{t('rules.colHits')}</th>
                                <th className="w-[56px] py-2 pl-2 pr-4 font-medium sm:pr-5"><span className="sr-only">{t('rules.colEdit')}</span></th>
                            </tr>
                        </thead>
                        <tbody>
                            {draft.rules.length === 0 ? (
                                <tr>
                                    <td colSpan={6} className="px-4 py-10 text-center text-sm text-muted-foreground sm:px-5">{t('rules.empty')}</td>
                                </tr>
                            ) : draft.rules.map((rule) => (
                                <tr
                                    key={rule.id}
                                    tabIndex={0}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    onClick={() => setEditing({ mode: 'edit', rule })}
                                    onKeyDown={(event) => {
                                        if (event.key === 'Enter' || event.key === ' ') {
                                            event.preventDefault();
                                            setEditing({ mode: 'edit', rule });
                                        }
                                    }}
                                    className="cursor-pointer border-b border-border/50 align-top transition-colors last:border-b-0 hover:bg-muted/40 focus-visible:bg-muted/40 focus-visible:outline-none"
                                >
                                    <td className="max-w-0 py-3 pl-4 pr-2 sm:pl-5">
                                        <div className="truncate text-sm font-semibold leading-5">{rule.name || rule.id}</div>
                                        <div className="truncate text-xs leading-5 text-muted-foreground">{rule.instructions}</div>
                                    </td>
                                    <td className="px-2 py-3">
                                        <Pill tone={rule.action === 'warn' ? 'warn' : 'bad'}>{rule.action === 'warn' ? t('rules.warn') : t('rules.block')}</Pill>
                                    </td>
                                    <td className="px-2 py-3 text-sm leading-5 tabular-nums">{rule.threshold.toFixed(2)}</td>
                                    <td className="px-2 py-3" onClick={(event) => event.stopPropagation()}>
                                        <Switch
                                            checked={rule.enabled}
                                            onCheckedChange={(enabled) => toggleRule(rule, enabled)}
                                            aria-label={`${rule.enabled ? t('rules.turnOff') : t('rules.turnOn')} ${rule.name || rule.id}`}
                                        />
                                    </td>
                                    <td className="px-2 py-3 text-right text-xs text-muted-foreground" title={t('rules.hitsUnavailable')}>—</td>
                                    <td className="py-3 pl-2 pr-4 sm:pr-5" onClick={(event) => event.stopPropagation()}>
                                        <button
                                            type="button"
                                    onClick={() => setEditing({ mode: 'edit', rule })}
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
            </Card>
            </div>
    </>);
}
