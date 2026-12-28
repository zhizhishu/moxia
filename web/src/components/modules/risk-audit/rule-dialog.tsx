'use client';

import { useState, type ReactNode } from 'react';
import { Check, Loader2, Trash2, X } from 'lucide-react';
import { useLocale, useTranslations } from 'next-intl';
import {
    DEFAULT_REQUEST_AUDIT_THRESHOLD,
    requestAuditRuleProblem,
    type RequestAuditAction,
    type RequestAuditRule,
} from '@/api/endpoints/request-audit';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { Switch } from '@/components/ui/switch';
import { HelpTip, Seg, btn, btnDanger, btnPrimary, chip, chipOn } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { SlideConfirm } from '../../ui/slide-confirm';
import { Disclosure } from './risk-fields';
import { normalizePresetLocale, type PresetLocale } from './rule-presets';
import { presetRuleSummary } from './rule-summaries';
import { ruleWithScope, type RuleTargets } from './rule-target-draft';
import { RuleTargetEditor } from './rule-target-editor';

// 规则名、判断指令和词条直接显示，「更多设置」只保留规则 ID。
// 字段：规则名 / 判断指令 / 动作 / 阈值 / 启用（高频，直出）+ 规则 ID / 字面词条（低频，收进「高级选项」）。
// 结构化表单、不手写 JSON。校验口径同后端（id 唯一非空、指令或词条至少一种、action ∈ {block,warn}、
// threshold ∈ (0,1]），服务端仍是最终判官。

const THRESHOLD_PRESETS = [0.7, 0.8, 0.85, 0.9];

const inputCls = 'h-9 w-full rounded-xl border border-input bg-background px-4 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring';

// 规则 ID 摘要和独立的词条计数。
type AdvancedCopy = {
    title: string;
    literalCount: (n: number) => string;
    plain: string;
};

const ADVANCED_COPY: Record<PresetLocale, AdvancedCopy> = {
    zh_hans: {
        title: '更多设置',
        literalCount: (n) => `${n} 条词条`,
        plain: '白话说明',
    },
    zh_hant: {
        title: '更多設定',
        literalCount: (n) => `${n} 條詞條`,
        plain: '白話說明',
    },
    en: {
        title: 'More settings',
        literalCount: (n) => `${n} ${n === 1 ? 'literal' : 'literals'}`,
        plain: 'In plain words',
    },
};

function Field({ label, tip, right, children }: {
    label: string;
    tip?: string;
    /** 仅保留在类型里兼容调用：提示行不再渲染（R2，一个概念只留一处说明）。 */
    hint?: string;
    right?: ReactNode;
    children: ReactNode;
}) {
    return (
        <div className="min-w-0">
            {/* 标签行固定 20px 行盒：带/不带 HelpTip 的字段高度一致，同一行里的输入框基线对齐。 */}
            <div className="mb-2 flex h-5 min-w-0 items-center gap-1 text-xs font-medium leading-5 text-muted-foreground">
                <span className="min-w-0 truncate" title={label}>{label}</span>
                {tip ? <HelpTip content={tip} /> : null}
                {right ? <span className="ml-auto shrink-0 font-normal">{right}</span> : null}
            </div>
            {children}
        </div>
    );
}

export function RuleDialog({ mode, rule, others, saving, onSave, onDelete, onClose }: {
    mode: 'create' | 'edit';
    /** 打开时的初值（编辑=现有规则，新建=blankRequestAuditRule）。 */
    rule: RequestAuditRule;
    /** 除这一条以外的规则：id 查重只看它们。 */
    others: RequestAuditRule[];
    saving: boolean;
    onSave: (next: RequestAuditRule) => void;
    onDelete: () => void;
    onClose: () => void;
}) {
    const t = useTranslations('riskAudit');
    const td = useTranslations('riskAudit.ruleDialog');
    const locale = normalizePresetLocale(useLocale());
    const copy = ADVANCED_COPY[locale];
    const [draft, setDraft] = useState<RequestAuditRule>(rule);
    const [targeted, setTargeted] = useState(rule.targets !== undefined);
    // Retain all three selections when switching scope before saving.
    const [targets, setTargets] = useState<RuleTargets>(rule.targets ?? {});
    const [confirmDelete, setConfirmDelete] = useState(false);
    // 阈值单独存原文：直接钳位数字态会在敲 "0.8" 的中间态（"0."）误判成非法。
    const [thresholdText, setThresholdText] = useState(rule.threshold > 0 ? String(rule.threshold) : '');
    // 字面词条也存原文：边打边拆分会把换行/逗号吞掉，回车就再也打不出第二条。
    const [literalsText, setLiteralsText] = useState((rule.literals ?? []).join('\n'));
    const literals = literalsText.split(/[\n,，]/).map((line) => line.trim()).filter(Boolean);
    const set = (patch: Partial<RequestAuditRule>) => setDraft((current) => ({ ...current, ...patch }));
    const parsedThreshold = Number.parseFloat(thresholdText);
    const value: RequestAuditRule = { ...draft, threshold: Number.isFinite(parsedThreshold) ? parsedThreshold : 0, literals };
    const scoped = ruleWithScope(value, targeted, targets);
    const problem = requestAuditRuleProblem(scoped ?? value, others);
    // 后端把「指令或词条至少一种」单独报出来，但弹窗里现成的只有 needInstructions 这条文案，直接复用（不新增 locale key）。
    const problemKey = problem === 'needInstructionsOrLiterals' ? 'needInstructions' : problem;
    const thresholdOk = value.threshold > 0 && value.threshold <= 1;
    // 预设规则的白话摘要（说清这条在防什么）；自定义 ID 没有摘要，整段不渲染。
    const summary = presetRuleSummary(value.id, locale);
    // 需要修正 ID 时不能把报错字段藏在折叠区。
    const advancedOpen = problem === 'needId' || problem === 'dupId';

    const submit = () => {
        if (problem || !scoped) return;
        onSave({ ...scoped, id: scoped.id.trim(), name: scoped.name.trim() });
    };

    return (
        <Dialog open onOpenChange={(next) => { if (!next) onClose(); }}>
            <DialogContent
                showCloseButton={false}
                aria-describedby={undefined}
                className="top-0 right-0 bottom-0 left-0 m-auto flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:p-0 sm:h-fit sm:max-h-[calc(100dvh-3rem)] sm:max-w-[720px]"
            >
                <div className="flex shrink-0 items-start justify-between gap-4 px-4 py-4 sm:px-6">
                    <div className="min-w-0">
                        <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2">
                            <span className="min-w-0 truncate text-lg font-semibold">{value.name.trim() || td('createTitle')}</span>
                            <span className={cn(
                                'shrink-0 rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap',
                                value.action === 'warn' ? 'bg-amber-500/15 text-amber-700 dark:text-amber-400' : 'bg-destructive/10 text-destructive',
                            )}>
                                {value.action === 'warn' ? t('rules.warn') : t('rules.block')}
                            </span>
                            <span className={cn(
                                'shrink-0 rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap',
                                value.enabled ? 'bg-primary/15 text-primary' : 'bg-muted text-muted-foreground',
                            )}>
                                {value.enabled ? td('enabledOn') : td('enabledOff')}
                            </span>
                        </DialogTitle>
                        {mode === 'edit' ? <div className="mt-1 truncate text-xs text-muted-foreground">#{rule.id}</div> : null}
                    </div>
                    <button type="button" aria-label={td('close')} onClick={onClose} className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:size-11">
                        <X className="size-4" />
                    </button>
                </div>

                <div className="min-h-0 flex-auto overflow-y-auto overscroll-contain px-4 py-4 sm:px-6">
                    <Field label={td('name')}>
                        <input
                            className={inputCls}
                            value={draft.name}
                            maxLength={60}
                            onChange={(event) => set({ name: event.target.value })}
                            placeholder={td('namePh')}
                            aria-label={td('name')}
                        />
                    </Field>

                    <div className="mt-4">
                        <Field
                            label={td('instructions')}
                            tip={td('instructionsTip')}
                            hint={td('instructionsHint')}
                            right={<span className="tabular-nums">{value.instructions.length} {td('chars')}</span>}
                        >
                            {summary ? (
                                <p className="mb-2 min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground">
                                    <span className="font-medium">{copy.plain} · </span>{summary}
                                </p>
                            ) : null}
                            <textarea
                                value={value.instructions}
                                onChange={(event) => set({ instructions: event.target.value })}
                                placeholder={td('instructionsPh')}
                                aria-label={td('instructions')}
                                className="min-h-32 w-full rounded-xl border border-border bg-background px-4 py-2 text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
                            />
                        </Field>
                    </div>

                    <label className="mt-2 flex min-h-11 min-w-0 cursor-pointer items-start gap-2 py-2">
                        <input type="checkbox" className="mt-1 size-4 shrink-0 accent-primary" checked={value.review_tool_intent === true}
                            disabled={saving} onChange={event => set({ review_tool_intent: event.target.checked })} />
                        <span className="min-w-0 text-sm">
                            {td('toolIntent')}
                            <span className="mt-1 block text-xs leading-5 text-muted-foreground">{td('toolIntentHint')}</span>
                        </span>
                    </label>
                {/* 字面词条（next-1130-3）：本地规则的第一段匹配。一行一条，大小写不敏感
                        子串匹配；命中即按本条动作处理，不打任何上游。与自然语言说明是两种
                        独立写法，可单用一种也可叠加——绝不把已有自然语言暗中改写成关键词。 */}
                    <div className="mt-4">
                        <Field
                            label={td('literals')}
                            tip={td('literalsTip')}
                            hint={td('literalsHint')}
                            right={<span className="tabular-nums">{copy.literalCount(literals.length)}</span>}
                        >
                            <textarea
                                value={literalsText}
                                onChange={(event) => setLiteralsText(event.target.value)}
                                placeholder={td('literalsPh')}
                                aria-label={td('literals')}
                                className="min-h-20 w-full rounded-xl border border-border bg-background px-4 py-2 font-mono text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
                            />
                        </Field>
                    </div>

                    <div className="mt-4 grid grid-cols-4 gap-4 md:grid-cols-8 md:items-start lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                        <Field label={td('action')} hint={td('actionHint')}>
                            <Seg
                                value={value.action}
                                onChange={(action) => set({ action })}
                                className="w-full"
                                itemClassName="flex-1"
                                options={[
                                    { value: 'block' as RequestAuditAction, label: t('rules.block') },
                                    { value: 'warn' as RequestAuditAction, label: t('rules.warn') },
                                ]}
                            />
                        </Field>
                        <Field label={td('threshold')} tip={td('thresholdTip')} hint={td('thresholdHint')}>
                            <div className="flex items-center gap-2">
                                <input
                                    type="number"
                                    min={0}
                                    max={1}
                                    step={0.05}
                                    value={thresholdText}
                                    onChange={(event) => setThresholdText(event.target.value)}
                                    aria-label={td('threshold')}
                                    className={cn(inputCls, 'w-24 tabular-nums', !thresholdOk && 'border-destructive')}
                                />
                                <span className="text-xs text-muted-foreground">{td('thresholdUnit')}</span>
                            </div>
                            <div className="mt-2 flex flex-wrap items-center gap-2">
                                {THRESHOLD_PRESETS.map((preset) => (
                                    <button
                                        key={preset}
                                        type="button"
                                        onClick={() => setThresholdText(String(preset))}
                                        aria-pressed={value.threshold === preset}
                                        data-compact="true"
                                        className={cn(chip, 'h-7 px-2 text-[11px] tabular-nums max-sm:min-h-11 active:scale-[0.97] motion-reduce:active:scale-100', value.threshold === preset && chipOn)}
                                    >
                                        {preset.toFixed(2)}
                                    </button>
                                ))}
                                <button
                                    type="button"
                                    data-compact="true"
                                    onClick={() => setThresholdText(String(DEFAULT_REQUEST_AUDIT_THRESHOLD))}
                                    className={cn(chip, 'h-7 px-2 text-[11px] max-sm:min-h-11 active:scale-[0.97] motion-reduce:active:scale-100', value.threshold === DEFAULT_REQUEST_AUDIT_THRESHOLD && chipOn)}
                                >
                                    {td('thresholdDefault')}
                                </button>
                            </div>
                        </Field>
                    </div>

                    <RuleTargetEditor
                        locale={locale} targeted={targeted} onMode={setTargeted} targets={targets} onTargets={setTargets}
                        rule={value} onError={(on_error) => set({ on_error })} invalid={!scoped}
                    />

                    <label className="mt-4 flex items-center gap-4">
                        <div className="min-w-0 flex-1">
                            <div className="text-sm font-medium">{td('enabled')}</div>
                            <div className="text-xs text-muted-foreground">{td('enabledHint')}</div>
                        </div>
                        <Switch checked={value.enabled} onCheckedChange={(enabled) => set({ enabled })} aria-label={td('enabled')} />
                    </label>

                    <Disclosure
                        className="mt-4"
                        title={copy.title}
                        summary={`#${value.id.trim() || '—'}`}
                        defaultOpen={advancedOpen}
                    >
                        <Field label={td('id')} tip={td('idTip')}>
                            <input
                                className={cn(inputCls, 'font-mono')}
                                value={draft.id}
                                maxLength={32}
                                onChange={(event) => set({ id: event.target.value })}
                                placeholder="r1"
                                aria-label={td('id')}
                            />
                        </Field>
                    </Disclosure>

                    {problem ? <span role="alert" className="mt-2 inline-block text-xs font-medium text-destructive">{td(`problem.${problemKey}`)}</span> : null}
                </div>

                <div className="flex shrink-0 flex-wrap items-center gap-2 bg-card px-4 py-4 sm:px-6">
                    {mode === 'edit' ? (confirmDelete ? (
                        <SlideConfirm
                            className="w-full sm:w-72"
                            label={td('confirmDelete')}
                            disabled={saving}
                            onConfirm={() => { setConfirmDelete(false); onDelete(); }}
                        />
                    ) : (
                        <button
                            type="button"
                            className={btnDanger}
                            disabled={saving}
                            onClick={() => setConfirmDelete(true)}
                            aria-label={td('delete')}
                            title={td('deleteHint')}
                        >
                            <Trash2 className="size-4" />
                            {td('delete')}
                        </button>
                    )) : null}
                    <button type="button" className={cn(btn, 'ml-auto')} onClick={onClose}>{td('cancel')}</button>
                    <button type="button" className={btnPrimary} disabled={saving || Boolean(problem) || !scoped} aria-busy={saving} onClick={submit}>
                        {saving ? <Loader2 className="size-4 animate-spin" /> : <Check className="size-4" />}
                        <span data-slot="state-stack">
                            <span key={String(saving)} data-state-label="">{saving ? t('overview.stateSaving') : td('save')}</span>
                            <span aria-hidden="true" data-ghost={td('save')} />
                            <span aria-hidden="true" data-ghost={t('overview.stateSaving')} />
                        </span>
                    </button>
                </div>
            </DialogContent>
        </Dialog>
    );
}
