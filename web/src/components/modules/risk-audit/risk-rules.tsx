'use client';
import { Pencil, Plus } from 'lucide-react';
import { blankRequestAuditRule, type RequestAuditRule } from '@/api/endpoints/request-audit';
import { Switch } from '@/components/ui/switch';
import { btn, btnPrimary } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { INTENT_ROW, IntentActions } from '../../ui/intent-actions';
import { Card } from './risk-fields';
import { PresetEmptyAction, RuleActionToggle, RulePresetStrip, RuleThresholdQuick } from './risk-rule-controls';
import { StageModeSeg } from './stage-controls';
import { presetRuleSummary } from './rule-summaries';
import { targetedReview, targetKinds, usesErrorPolicy } from './rule-target-draft';
import { ruleTargetText } from './rule-target-text';
import type { useRiskAuditPage } from './use-risk-audit-page';
type RiskAuditState = ReturnType<typeof useRiskAuditPage>;
type Translate = RiskAuditState['t'];
function RuleName({ rule, t }: { rule: RequestAuditRule; t: Translate }) {
    return (
        <span className="flex min-w-0 items-center gap-1 text-sm font-semibold leading-5">
            <span className="min-w-0 truncate">{rule.name || rule.id}</span>
            {rule.literals?.some((word) => word.trim()) && (
                <span className="shrink-0 text-primary" title={t('stage.local')}>①</span>
            )}
            {rule.instructions?.trim() && (
                <span className="shrink-0 text-primary" title={t('stage.decision')}>③</span>
            )}
        </span>
    );
}
function RuleDescription({ rule, locale }: { rule: RequestAuditRule; locale: string }) {
    const text = presetRuleSummary(rule.id, locale) ?? rule.instructions;
    const copy = ruleTargetText(locale);
    const ids = targetKinds.flatMap((kind) => {
        const values = rule.targets?.[kind];
        return values?.length ? [`${copy.kinds[kind]} ${values.map((v) => `#${v}`).join(', ')}`] : [];
    });
    const policy = usesErrorPolicy(rule) ? ` · ${copy.onError}: ${rule.on_error ? copy[rule.on_error] : copy.defaultError}` : '';
    const scope = rule.targets === undefined ? copy.shared : `${copy.targeted}: ${ids.join(' · ') || copy.needTarget}${policy}`;
    return <>
        {text && <span className="block line-clamp-1 break-words text-xs leading-5 text-muted-foreground" title={rule.instructions || text}>{text}</span>}
        <span className="block line-clamp-2 break-words text-xs leading-5 text-muted-foreground" title={scope}>{scope}</span>
    </>;
}
function RuleKeywords({ rule, className }: { rule: RequestAuditRule; className?: string }) {
    const keywords = rule.literals ?? [];
    if (keywords.length === 0) return <span className={cn('text-xs text-muted-foreground', className)}>—</span>;
    return (
        <span className={cn('min-w-0 break-words text-xs leading-5 text-muted-foreground', className)} title={keywords.join(' · ')}>
            {keywords.join(' · ')}
        </span>
    );
}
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
export function renderRiskRules(state: RiskAuditState) {
    const { t, draft, setEditing, toggleRule, enabledRules, locale } = state;
    const hits = state.costQuery?.data?.rule_hits;
    const counts = new Map(hits?.map(({ rule_id, hits }) => [rule_id, hits]));
    const hitCount = (rule: RequestAuditRule) => hits ? counts.get(rule.id) ?? 0 : '—';
    const alwaysReview = (rule: RequestAuditRule) => rule.instructions?.trim() ? (
        <label className="inline-flex items-center gap-2 text-xs max-lg:min-h-11" onClick={(event) => event.stopPropagation()}>
            <input type="checkbox" checked={targetedReview(rule) || !!rule.always_review} disabled={targetedReview(rule)}
                onChange={(event) => { if (!targetedReview(rule)) state.patchRule(rule, { always_review: event.target.checked }); }} />
            {t('rules.alwaysReview')}
        </label>
    ) : null;
    const edit = (rule: RequestAuditRule) => setEditing({ mode: 'edit', rule });
    return (
        <div className="min-w-0 max-w-full overflow-x-clip">
            <Card
                step="①"
                title={t('stage.local')}
                actions={<>
                    <StageModeSeg state={state} stage="local" />
                    <div className="ml-auto flex min-w-0 max-w-full items-center gap-2">
                        <button type="button" className={cn(btnPrimary, 'h-8 min-w-0 max-w-full active:scale-[0.97] motion-reduce:active:scale-100')} onClick={() => setEditing({ mode: 'create', rule: blankRequestAuditRule(draft.rules.length + 1, draft.threshold) })}>
                            <Plus className="size-4 shrink-0" />
                            <span className="min-w-0 truncate">{t('rules.new')}</span>
                        </button>
                    </div>
                </>}
                footer={(
                    <span className="min-w-0 max-w-full break-words">{t('rules.footer', { n: draft.rules.length, on: enabledRules })}</span>
                )}
            >
                <RulePresetStrip state={state} />
                <div className="relative hidden w-full min-w-0 max-w-full overflow-x-auto lg:block">
                    <table className="w-full text-sm">
                        <thead>
                            <tr className="border-b border-hairline text-left text-xs text-muted-foreground">
                                <th className="py-2 pl-4 pr-2 font-medium sm:pl-6">{t('rules.colRule')}</th>
                                <th className="w-[160px] px-2 py-2 font-medium">{t('rules.colKeywords')}</th>
                                <th className="w-[112px] px-2 py-2 font-medium">{t('rules.colAction')}</th>
                                <th className="w-44 whitespace-nowrap px-2 py-2 font-medium">{t('rules.colThreshold')}</th>
                                <th className="px-2 py-2 font-medium">{t('rules.hits7d')}</th>
                                <th className="w-[72px] px-2 py-2 font-medium">{t('rules.colEnabled')}</th>
                                <th className="w-[96px] py-2 pl-2 pr-4 font-medium sm:pr-6"><span className="sr-only">{t('rules.colEdit')}</span></th>
                            </tr>
                        </thead>
                        <tbody>
                            {draft.rules.length === 0 ? (
                                <tr>
                                    <td colSpan={7} className="px-4 py-8 text-center text-sm text-muted-foreground sm:px-6">
                                        {t('rules.empty')}
                                        <PresetEmptyAction state={state} />
                                    </td>
                                </tr>
                            ) : draft.rules.map((rule) => (
                                <tr
                                    key={rule.id}
                                    data-rule-id={rule.id}
                                    tabIndex={0}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    onClick={() => edit(rule)}
                                    onKeyDown={(event) => {
                                        if (event.target !== event.currentTarget) return;
                                        if (event.key === 'Enter' || event.key === ' ') {
                                            event.preventDefault();
                                            edit(rule);
                                        }
                                    }}
                                    className={cn(INTENT_ROW, 'cursor-pointer border-b border-hairline align-top transition-colors last:border-b-0 hover:bg-surface-region focus-visible:bg-surface-region focus-visible:outline-none')}
                                >
                                    <td className="max-w-0 py-4 pl-4 pr-2 sm:pl-6">
                                        <RuleName rule={rule} t={t} />
                                        <RuleDescription rule={rule} locale={locale} />
                                        {alwaysReview(rule)}
                                    </td>
                                    <td className="max-w-0 px-2 py-4"><RuleKeywords rule={rule} className="line-clamp-2" /></td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <RuleActionToggle state={state} rule={rule} />
                                    </td>
                                    <td className="px-2 py-4" onClick={(event) => event.stopPropagation()}>
                                        <RuleThresholdQuick state={state} rule={rule} />
                                    </td>
                                    <td className="px-2 py-4 tabular-nums">{hitCount(rule)}</td>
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
                <ul className="space-y-2 lg:hidden">
                    {draft.rules.length === 0 ? (
                        <li className="px-4 py-8 text-center text-sm text-muted-foreground">
                            {t('rules.empty')}
                            <PresetEmptyAction state={state} />
                        </li>
                    ) : draft.rules.map((rule) => (
                        <li key={rule.id} data-rule-id={rule.id} className={cn(INTENT_ROW, 'flex min-w-0 max-w-full flex-col gap-2 px-4 py-4')}>
                            <div className="flex min-w-0 max-w-full items-start gap-2">
                                <button
                                    type="button"
                                    onClick={() => edit(rule)}
                                    aria-label={t('rules.editRule', { name: rule.name || rule.id })}
                                    className="min-w-0 flex-1 text-left"
                                >
                                    <RuleName rule={rule} t={t} />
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
                            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                                {alwaysReview(rule)}<span>{t('rules.hits7d')} · {hitCount(rule)}</span>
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
