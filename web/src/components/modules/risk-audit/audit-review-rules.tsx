'use client';

import { useState } from 'react';
import type { RequestAuditRecord, RequestAuditRule } from '@/api/endpoints/request-audit';
import { Input } from '@/components/ui/input';
import { btn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { normalizePresetLocale } from './rule-presets';
import { compareThresholds, currentRuleHits, type TrialInputs } from './audit-review-trial';

const copy = {
    zh_hans: {
        current: '当前规则（非历史版本）', missing: '当前配置中已找不到这条规则', edit: '编辑此规则',
        blockAction: '拦截', warn: '警告', off: '已停用', threshold: '决策阈值', terms: '词条',
        trial: '两条样例试算', scope: '手填分数，达到阈值按拦截计。不调用模型，不改配置。',
        allow: '应放行的分数', block: '应拦截的分数', original: '原阈值', candidate: '候选阈值',
        invalid: '分数须在 0 到 1 之间，阈值须大于 0 且不超过 1。', falsePositive: '错拦', falseNegative: '漏拦',
    },
    zh_hant: {
        current: '目前規則（非歷史版本）', missing: '目前設定中已找不到這條規則', edit: '編輯此規則',
        blockAction: '攔截', warn: '警告', off: '已停用', threshold: '決策閾值', terms: '詞條',
        trial: '兩筆樣例試算', scope: '手填分數，達到閾值按攔截計。不呼叫模型，不改設定。',
        allow: '應放行的分數', block: '應攔截的分數', original: '原閾值', candidate: '候選閾值',
        invalid: '分數須在 0 到 1 之間，閾值須大於 0 且不超過 1。', falsePositive: '誤攔', falseNegative: '漏攔',
    },
    en: {
        current: 'Current rules (not historical versions)', missing: 'Not found in the current configuration', edit: 'Edit this rule',
        blockAction: 'Block', warn: 'Warn', off: 'Disabled', threshold: 'Decision threshold', terms: 'Terms',
        trial: 'Two-sample trial', scope: 'Enter scores manually. Scores at or above the threshold count as blocked. No model calls or configuration changes.',
        allow: 'Score to allow', block: 'Score to block', original: 'Original threshold', candidate: 'Candidate threshold',
        invalid: 'Scores must be 0–1. Thresholds must be greater than 0 and at most 1.', falsePositive: 'False positives', falseNegative: 'False negatives',
    },
};

export function ThresholdTrial({ locale, threshold }: { locale: string; threshold?: number }) {
    const text = copy[normalizePresetLocale(locale)];
    const [inputs, setInputs] = useState<TrialInputs>({ allow: '', block: '', original: '', candidate: '' });
    const values = threshold === undefined ? inputs : { ...inputs, original: String(threshold) };
    const result = compareThresholds(values);
    const complete = Object.values(values).every((value) => value.trim() !== '');
    return (
        <details className="min-w-0 text-xs">
            <summary className="min-h-8 w-fit cursor-pointer py-2 font-medium text-primary max-md:min-h-11">{text.trial}</summary>
            <div className="min-w-0 space-y-2 pb-2">
                <p className="text-muted-foreground">{text.scope}</p>
                <div className="grid min-w-0 grid-cols-2 gap-2 lg:grid-cols-4">
                    {(['allow', 'block', 'original', 'candidate'] as const).map((key) => (
                        <label key={key} className="min-w-0 space-y-2">
                            <span className="block">{text[key]}</span>
                            <Input type="text" inputMode="decimal" autoComplete="off" value={values[key]}
                                className="tabular-nums read-only:bg-muted max-md:min-h-11"
                                readOnly={key === 'original' && threshold !== undefined}
                                onChange={(event) => setInputs({ ...inputs, [key]: event.target.value })} />
                        </label>
                    ))}
                </div>
                <div aria-live="polite" className="space-y-2 tabular-nums">
                    {result ? (['original', 'candidate'] as const).map((key) => (
                        <div key={key} className="grid grid-cols-3 gap-2">
                            <span>{text[key]} {result[key].threshold}</span>
                            <span>{text.falsePositive} {result[key].falsePositive}</span>
                            <span>{text.falseNegative} {result[key].falseNegative}</span>
                        </div>
                    )) : complete ? <span className="text-destructive">{text.invalid}</span> : null}
                </div>
            </div>
        </details>
    );
}

type RuleProps = {
    record: RequestAuditRecord;
    rules: RequestAuditRule[];
    locale: string;
    disabled: boolean;
    onEdit: (rule: RequestAuditRule) => void;
};

export function ReviewRules({ record, rules, locale, disabled, onEdit }: RuleProps) {
    const hits = currentRuleHits(record, rules);
    if (!hits.length) return null;
    const text = copy[normalizePresetLocale(locale)];
    return (
        <div className="min-w-0 space-y-2">
            <p className="font-medium">{text.current}</p>
            {hits.map(({ id, rule }) => rule ? (
                <div key={id} className="min-w-0 space-y-2">
                    <div className="flex items-start justify-between gap-4">
                        <div className="min-w-0">
                            <span className="font-semibold" title={id}>{rule.name || id}</span>
                            <span className="mt-1 block text-xs text-muted-foreground">{[
                                !rule.enabled && text.off, rule.action === 'block' ? text.blockAction : text.warn,
                                rule.instructions.trim() && `${text.threshold} ${rule.threshold}`,
                            ].filter(Boolean).join(' · ')}</span>
                        </div>
                        <button type="button" disabled={disabled} className={cn(btn, 'text-xs max-md:min-h-11')}
                            aria-label={`${text.edit} ${id}`} onClick={() => onEdit(rule)}>{text.edit}</button>
                    </div>
                    {rule.instructions && <p className="whitespace-pre-wrap">{rule.instructions}</p>}
                    {!!rule.literals?.length && <p>{text.terms} · {rule.literals.join(' · ')}</p>}
                    {record.method === 'decisions' && rule.enabled && rule.action === 'block' && rule.instructions.trim() && (
                        <ThresholdTrial locale={locale} threshold={rule.threshold} />
                    )}
                </div>
            ) : <p key={id} className="text-muted-foreground">{id} · {text.missing}</p>)}
        </div>
    );
}
