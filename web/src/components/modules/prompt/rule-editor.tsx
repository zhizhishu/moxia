'use client';

import { useEffect, useState, type ReactNode } from 'react';
import { Check, Copy, Loader2, Save, Trash2, WandSparkles, X } from 'lucide-react';
import type {
    PromptAudience,
    PromptRule,
    PromptRuleChannelMode,
    PromptRuleModelMode,
    PromptRulePosition,
} from '@/api/endpoints/prompt-rule';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { cn } from '@/lib/utils';
import { InfoTip } from '../dashboard/parts';
import { appendIdentityPreset } from './prompt-identity';
import {
    type PromptRuleDraft,
    type PromptRuleDraftState,
    blankPromptRuleDraft,
    coApplicableRules,
    promptRuleFromSaved,
    promptRuleModelsTextSync,
    promptRuleOneLineSummary,
    promptRuleSaveProblem,
    promptRuleValuesEqual,
} from './rule-model';

// 规则编辑（稿 04）：点表格行弹出的 860 宽居中弹窗。
// 字段与抽屉/右栏时代一条不少：规则名字 / 放哪里 / 内容 / 管哪些方案（含没选方案的 Key）/
// 走哪些渠道（所有 · 只在这些 · 除了这些）/ 哪些模型（所有 · 指定，尾星通配）/ 对谁。
// 所有修改仍先落在草稿里，点「保存」才发 create/update；删除要二次确认；复制直接在服务端建副本。
// 新建时上面多一块「快速模板」（品牌助手设置），编辑已有规则时不出现，免得一键覆盖写好的内容。

function SegControl<T extends string>({
    value,
    options,
    onChange,
    label,
    disabled,
}: {
    value: T;
    options: ReadonlyArray<{ value: T; label: string }>;
    onChange: (value: T) => void;
    label: string;
    disabled?: boolean;
}) {
    return (
        <div
            role="radiogroup"
            aria-label={label}
            data-compact="true"
            className={cn('flex min-h-9 w-full max-w-full items-center overflow-x-auto rounded-xl border border-input bg-muted/40 p-0.5 text-xs', disabled && 'opacity-50')}
        >
            {options.map((option) => (
                <button
                    key={option.value}
                    type="button"
                    role="radio"
                    aria-checked={value === option.value}
                    disabled={disabled}
                    data-compact="true"
                    onClick={() => onChange(option.value)}
                    title={option.label}
                    className={cn(
                        'min-h-8 flex-1 shrink-0 rounded-lg px-2 transition-colors',
                        value === option.value ? 'bg-background font-medium text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground',
                        disabled && 'cursor-not-allowed',
                    )}
                >
                    {option.label}
                </button>
            ))}
        </div>
    );
}

function ToggleChip({
    active,
    onClick,
    title,
    children,
}: {
    active: boolean;
    onClick: () => void;
    title?: string;
    children: ReactNode;
}) {
    return (
        <button
            type="button"
            role="checkbox"
            aria-checked={active}
            title={title}
            onClick={onClick}
            className={cn(
                'min-h-9 shrink-0 rounded-full border px-3 text-[13px] transition-colors',
                active
                    ? 'border-primary/50 bg-primary/10 font-semibold text-primary before:content-["✓_"]'
                    : 'border-border bg-card text-muted-foreground hover:text-foreground',
            )}
        >
            {children}
        </button>
    );
}

const SEGMENT_POSITION_OPTIONS: ReadonlyArray<{ value: PromptRulePosition; label: string }> = [
    { value: 'before', label: '放在前面' },
    { value: 'after', label: '放在后面' },
];

const CHANNEL_MODE_OPTIONS: ReadonlyArray<{ value: PromptRuleChannelMode; label: string }> = [
    { value: 'all', label: '所有渠道' },
    { value: 'include', label: '只在这些' },
    { value: 'exclude', label: '除了这些' },
];

const MODEL_MODE_OPTIONS: ReadonlyArray<{ value: PromptRuleModelMode; label: string }> = [
    { value: 'all', label: '所有模型' },
    { value: 'selected', label: '指定' },
];

const AUDIENCE_OPTIONS: ReadonlyArray<{ value: PromptAudience; label: string }> = [
    { value: 'all', label: '所有用户' },
    { value: 'admin_only', label: '仅管理员 Key' },
];

/** 作用范围里的一个字段：标题（可带 ⓘ）+ 控件 + 一句灰话。 */
function ScopeField({ label, tip, hint, children }: { label: string; tip?: string; hint?: string; children: ReactNode }) {
    return (
        <div className="min-w-0">
            <div className="mb-1.5 flex items-center gap-1 text-xs font-medium text-muted-foreground">
                {label}
                <InfoTip label={`${label}说明`}>{tip}</InfoTip>
            </div>
            {children}
            {hint ? <div className="mt-1.5 text-[11px] leading-5 text-muted-foreground">{hint}</div> : null}
        </div>
    );
}

/** 模型 pattern：一行一个（逗号也认），去空、去重、保序。 */
function parseModelPatterns(input: string): string[] {
    return input.split(/[\n,，]/).map((p) => p.trim()).filter((p, i, list) => p && list.indexOf(p) === i);
}

export type PlanOption = { id: number; name: string };
export type ChannelOption = { id: number; name: string };

export type RuleEditorProps = {
    /** 被编辑的已保存规则；null = 新建草稿（值来自 draft）。 */
    saved: PromptRule | null;
    /** 选中条目的草稿；null = 还没改过（直接用 saved）。 */
    draft: PromptRuleDraftState | null;
    saving: boolean;
    copying: boolean;
    deleting: boolean;
    plans: PlanOption[];
    channels: ChannelOption[];
    /** 方案 id → 显示名。 */
    planNames: Map<number, string>;
    /** 渠道 id → 显示名。 */
    channelNames: Map<number, string>;
    savedRules: PromptRule[];
    /** 品牌助手设置生成的模板文字；空串时禁用「插入模板」。 */
    identityPreset: string;
    /** 快速模板那一块（只有新建时才传）：收进「新建规则」弹窗里。 */
    identitySlot?: ReactNode;
    onChange: (mutate: (current: PromptRuleDraft) => PromptRuleDraft) => void;
    onSave: () => void;
    onDelete: () => void;
    onCopy: () => void;
    onClose: () => void;
    onJumpToPreview: () => void;
};

export function RuleEditor({
    saved,
    draft,
    saving,
    copying,
    deleting,
    plans,
    channels,
    planNames,
    channelNames,
    savedRules,
    identityPreset,
    identitySlot,
    onChange,
    onSave,
    onDelete,
    onCopy,
    onClose,
    onJumpToPreview,
}: RuleEditorProps) {
    const [confirmDelete, setConfirmDelete] = useState(false);
    // 删除的二次确认 6 秒不点就自动撤销。
    useEffect(() => {
        if (!confirmDelete) return;
        const timer = setTimeout(() => setConfirmDelete(false), 6000);
        return () => clearTimeout(timer);
    }, [confirmDelete]);

    const value = draft?.value ?? (saved ? promptRuleFromSaved(saved) : blankPromptRuleDraft());

    // 模型输入框显示用户敲的原文（尾逗号/尾换行不能被吃掉），解析后的值才进草稿。
    const patternSignature = value.models.join('\n');
    const [patternsText, setPatternsText] = useState(patternSignature);
    const [seenPatternSignature, setSeenPatternSignature] = useState(patternSignature);
    if (patternSignature !== seenPatternSignature) {
        setSeenPatternSignature(patternSignature);
        // 外部值真变了才覆写；只是尾分隔符不同就保留正在敲的原文。
        const next = promptRuleModelsTextSync(patternsText, patternSignature);
        if (next !== null) setPatternsText(next);
    }

    const dirty = draft ? !promptRuleValuesEqual(draft.value, draft.baseline) : false;
    const saveProblem = promptRuleSaveProblem(value);
    const coRules = coApplicableRules(value, savedRules);

    return (
        <Dialog open onOpenChange={(next) => { if (!next) onClose(); }}>
            <DialogContent showCloseButton={false} aria-describedby={undefined}
                className="top-0 right-0 bottom-0 left-0 m-auto flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] w-[calc(100vw-1rem)] max-w-full translate-none flex-col gap-0 overflow-hidden rounded-3xl border-border bg-card p-0 sm:p-0 sm:h-fit sm:max-h-[calc(100dvh-3rem)] sm:max-w-[860px]">
                <div className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-4 py-4 pr-4 sm:px-5">
                    <div className="min-w-0">
                        <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2">
                            <span className="min-w-0 truncate text-lg font-semibold">{value.name.trim() || '新建规则'}</span>
                            <Badge variant={value.enabled ? 'secondary' : 'outline'} className="shrink-0">
                                {value.enabled ? '已启用' : '未启用'}
                            </Badge>
                            <span className="shrink-0 rounded-full border border-border px-2 py-0.5 text-xs font-normal whitespace-nowrap">
                                {value.position === 'after' ? '放在后面' : '放在前面'}
                            </span>
                        </DialogTitle>
                        <div className="mt-1 truncate text-xs text-muted-foreground">
                            {saved ? `#${saved.id} · ` : ''}
                            {promptRuleOneLineSummary(value, planNames, channelNames)}
                        </div>
                    </div>
                    <button type="button" aria-label="关闭" onClick={onClose} className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground max-sm:size-11">
                        <X className="size-4" />
                    </button>
                </div>

                <div className="min-h-0 flex-auto overflow-y-auto overscroll-contain px-4 py-4 sm:px-5">
                    {identitySlot}

                    <div className="grid grid-cols-4 gap-3 md:grid-cols-8 md:items-start lg:grid-cols-12">
                        <label className="col-span-4 block min-w-0 md:col-span-5 lg:col-span-8">
                            <div className="mb-1.5 text-xs font-medium text-muted-foreground">规则名字</div>
                            <input value={value.name} maxLength={191} disabled={saving} placeholder="规则名字，比如：品牌身份" aria-label="规则名字"
                                onChange={(event) => onChange((current) => ({ ...current, name: event.target.value }))}
                                className="h-9 w-full min-w-0 rounded-xl border border-input bg-background px-3 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring" />
                        </label>
                        <div className="col-span-4 min-w-0 md:col-span-3 lg:col-span-4">
                            <div className="mb-1.5 text-xs font-medium text-muted-foreground">放哪里</div>
                            <SegControl label="放哪里" disabled={saving} value={value.position} options={SEGMENT_POSITION_OPTIONS}
                                onChange={(position) => onChange((current) => ({ ...current, position: position as PromptRulePosition }))} />
                        </div>
                    </div>

                    <div className="mt-3">
                        <div className="mb-1.5 flex items-center gap-1 text-xs font-medium text-muted-foreground">
                            <label htmlFor="prompt-rule-text">内容</label>
                            <InfoTip label="内容说明">请求自带的 system / developer 提示词保留，这段只是按「放哪里」拼进去。</InfoTip>
                            <span className="ml-auto font-normal tabular-nums">{value.text.length} 字</span>
                        </div>
                        <textarea id="prompt-rule-text" value={value.text} aria-label={saved ? `${saved.name} 内容` : '新规则内容'} placeholder="写一段系统提示词；请求命中时按「放哪里」加进去。"
                            onChange={(event) => onChange((current) => ({ ...current, text: event.target.value }))}
                            disabled={saving}
                            className="min-h-36 w-full rounded-xl border border-border bg-background px-3 py-2 text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring" />
                        <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                            <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                data-compact="true"
                                className="h-8 shrink-0 rounded-xl px-2 max-sm:min-h-0 max-sm:min-w-0"
                                disabled={saving || !identityPreset}
                                onClick={() => onChange((current) => ({ ...current, text: appendIdentityPreset(current.text, identityPreset) }))}
                                title="只把模板填进这条草稿，不自动保存、启用或删除原内容"
                            >
                                <WandSparkles className="size-4" />
                                插入模板
                            </Button>
                            <span>请求自带的 system / developer 提示词保留，这段只是按「放哪里」拼到它前面/后面。</span>
                        </div>
                    </div>

                    <div className="mt-4 border-t border-border/70 pt-3">
                        <div className="mb-3 flex flex-wrap items-center gap-1">
                            <h4 className="text-sm font-semibold">作用范围</h4>
                            <InfoTip label="作用范围说明">方案、渠道、模型、对谁都是过滤条件；全选就是全局规则，任何请求都命中。</InfoTip>
                            <span className="ml-auto text-[11px] text-muted-foreground">都不选 = 全局规则，任何请求都命中</span>
                        </div>

                        <div className="grid grid-cols-4 gap-4 md:grid-cols-8 md:items-start lg:grid-cols-12">
                            <div className="col-span-4 min-w-0 space-y-4 md:col-span-4 lg:col-span-6">
                                <ScopeField
                                    label="管哪些方案"
                                    tip="用户调用时用的方案代号，比如 vip、svip；「没选方案的 Key」管住没绑定方案的 API key。"
                                    hint="勾「所有方案」= 含没选方案的 Key；点名某个方案就只管它。"
                                >
                                    <div className="flex flex-wrap gap-1.5" role="group" aria-label="管哪些方案">
                                        <ToggleChip
                                            active={value.plan_mode === 'all'}
                                            onClick={() => onChange((current) => ({ ...current, plan_mode: 'all', plan_ids: [], include_no_plan: false }))}
                                            title="所有 key（含没选方案的）都管"
                                        >
                                            所有方案
                                        </ToggleChip>
                                        {plans.map((plan) => (
                                            <ToggleChip
                                                key={plan.id}
                                                active={value.plan_mode === 'selected' && value.plan_ids.includes(plan.id)}
                                                onClick={() => onChange((current) => ({
                                                    ...current,
                                                    plan_mode: 'selected',
                                                    plan_ids: current.plan_mode === 'selected' && current.plan_ids.includes(plan.id)
                                                        ? current.plan_ids.filter((id) => id !== plan.id)
                                                        : [...current.plan_ids, plan.id],
                                                }))}
                                                title={plan.name}
                                            >
                                                {plan.name}
                                            </ToggleChip>
                                        ))}
                                        <ToggleChip
                                            active={value.plan_mode === 'selected' && value.include_no_plan}
                                            onClick={() => onChange((current) => ({ ...current, plan_mode: 'selected', include_no_plan: !(current.plan_mode === 'selected' && current.include_no_plan) }))}
                                            title="没绑定任何方案的 API key 也管上"
                                        >
                                            没选方案的 Key
                                        </ToggleChip>
                                    </div>
                                </ScopeField>

                                <ScopeField
                                    label="走哪些渠道"
                                    tip="按最后真正转发到的渠道算。"
                                    hint="选「只在这些 / 除了这些」时点渠道名勾选。"
                                >
                                    <SegControl
                                        label="走哪些渠道"
                                        disabled={saving}
                                        value={value.channel_mode}
                                        options={CHANNEL_MODE_OPTIONS}
                                        onChange={(mode) => onChange((current) => ({ ...current, channel_mode: mode as PromptRuleChannelMode }))}
                                    />
                                    {value.channel_mode !== 'all' ? (
                                        <div className="mt-2 flex flex-wrap gap-1.5" role="group" aria-label="勾选渠道">
                                            {channels.map((channel) => (
                                                <ToggleChip
                                                    key={channel.id}
                                                    active={value.channel_ids.includes(channel.id)}
                                                    onClick={() => onChange((current) => ({
                                                        ...current,
                                                        channel_ids: current.channel_ids.includes(channel.id)
                                                            ? current.channel_ids.filter((id) => id !== channel.id)
                                                            : [...current.channel_ids, channel.id],
                                                    }))}
                                                    title={`#${channel.id} ${channel.name}`}
                                                >
                                                    {channel.name}
                                                </ToggleChip>
                                            ))}
                                        </div>
                                    ) : null}
                                </ScopeField>
                            </div>

                            <div className="col-span-4 min-w-0 space-y-4 md:col-span-4 lg:col-span-6">
                                <ScopeField
                                    label="哪些模型"
                                    tip="精确名或 claude-* 尾星通配，一行一个。"
                                    hint="「指定」时一行一个，支持尾星通配，比如 claude-*。"
                                >
                                    <SegControl
                                        label="哪些模型"
                                        disabled={saving}
                                        value={value.model_mode}
                                        options={MODEL_MODE_OPTIONS}
                                        onChange={(mode) => onChange((current) => ({ ...current, model_mode: mode as PromptRuleModelMode }))}
                                    />
                                    {value.model_mode === 'selected' ? (
                                        <textarea
                                            value={patternsText}
                                            disabled={saving}
                                            onChange={(event) => {
                                                const raw = event.target.value;
                                                // 显示原文，草稿里存解析后的值：占位、保存、脏判定都用后者。
                                                setPatternsText(raw);
                                                onChange((current) => ({ ...current, models: parseModelPatterns(raw) }));
                                            }}
                                            placeholder={'一行一个，比如：claude-* / gemini-2.5-pro'}
                                            aria-label="模型 pattern（一行一个，支持尾星通配）"
                                            className="mt-2 min-h-20 w-full rounded-xl border border-border bg-background px-3 py-2
                                                font-mono text-sm leading-6 text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring whitespace-pre"
                                        />
                                    ) : null}
                                </ScopeField>

                                <ScopeField label="对谁" tip="先选「仅管理员」自己试，没问题再放开。" hint="先对管理员自己试，没问题再放开给普通用户。">
                                    <SegControl
                                        label="对谁"
                                        disabled={saving}
                                        value={value.audience}
                                        options={AUDIENCE_OPTIONS}
                                        onChange={(audience) => onChange((current) => ({ ...current, audience: audience as PromptAudience }))}
                                    />
                                </ScopeField>
                            </div>
                        </div>

                        {dirty && saveProblem ? <span role="alert" className="mt-2 inline-block text-xs font-medium text-destructive">{saveProblem}</span> : null}
                        {dirty && !saveProblem ? <span className="mt-2 inline-block text-xs font-medium text-amber-600">有未保存草稿</span> : null}

                        <div className="mt-3 rounded-2xl bg-primary/5 px-3 py-2 text-sm leading-6">
                            <b>一句话：</b>
                            {promptRuleOneLineSummary(value, planNames, channelNames)}
                            <button
                                type="button"
                                className="ml-2 inline-flex items-center font-semibold text-primary underline-offset-2 hover:underline"
                                onClick={onJumpToPreview}
                            >
                                去合并预览看效果 ›
                            </button>
                        </div>

                        {coRules.length ? (
                            <div className="mt-2 text-xs leading-5 text-muted-foreground">
                                和另外 {coRules.length} 条规则会同时生效：
                                <ul className="mt-0.5 leading-5">
                                    {coRules.map((co) => (
                                        <li key={co.id} className="min-w-0">
                                            <span className="font-medium text-foreground">「{co.name}」</span>
                                            <span className="break-words">{promptRuleOneLineSummary(promptRuleFromSaved(co), planNames, channelNames)}</span>
                                        </li>
                                    ))}
                                </ul>
                            </div>
                        ) : (
                            <div className="mt-2 text-xs leading-5 text-muted-foreground">和其它规则不会同时命中同一个请求。</div>
                        )}
                    </div>
                </div>

                {/* 手机两行两组：删除/复制 与 取消/保存，不靠 flex-wrap 随机折行；桌面仍是一行。 */}
                <div className="flex shrink-0 flex-col gap-2 border-t border-border bg-card px-4 py-3 sm:flex-row sm:items-center sm:px-5">
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            data-compact="true"
                            className="h-9 shrink-0 rounded-xl px-2 text-destructive max-sm:min-h-0 max-sm:min-w-0"
                            disabled={deleting || !saved}
                            onClick={confirmDelete ? () => { setConfirmDelete(false); onDelete(); } : () => setConfirmDelete(true)}
                            aria-label={confirmDelete ? '确认删除这条规则' : '删除这条规则'}
                            title={!saved ? '这条还没保存过，不用删' : confirmDelete ? '再点一次就删掉' : '删除这条规则需要两次确认'}
                        >
                            {deleting ? <Loader2 className="size-4 animate-spin" /> : <Trash2 className="size-4" />}
                            {confirmDelete ? '确认删除' : '删除'}
                        </Button>
                        <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            data-compact="true"
                            className="h-9 shrink-0 rounded-xl px-2 max-sm:min-h-0 max-sm:min-w-0"
                            disabled={saving || copying || !saved}
                            onClick={onCopy}
                            title={!saved ? '先保存这条，才能复制' : '按保存过的内容复制一条新规则'}
                        >
                            {copying ? <Loader2 className="size-4 animate-spin" /> : <Copy className="size-4" />}
                            复制为副本
                        </Button>
                    </div>
                    <div className="flex min-w-0 items-center gap-2 sm:ml-auto">
                        <Button type="button" variant="outline" data-compact="true" className="h-9 flex-1 rounded-xl px-3 sm:flex-none max-sm:min-h-0 max-sm:min-w-0" onClick={onClose}>取消</Button>
                        <Button
                            type="button"
                            size="sm"
                            variant={dirty && !saveProblem ? 'default' : 'outline'}
                            data-compact="true"
                            className="h-9 flex-1 rounded-xl px-3 sm:flex-none max-sm:min-h-0 max-sm:min-w-0"
                            disabled={saving || !dirty || Boolean(saveProblem)}
                            onClick={onSave}
                            title={dirty ? (saveProblem ?? (saved ? '保存这条的改动' : '保存新规则')) : '没有改动'}
                        >
                            {saving ? <Loader2 className="size-4 animate-spin" /> : dirty && !saveProblem ? <Check className="size-4" /> : <Save className="size-4" />}
                            保存
                        </Button>
                    </div>
                </div>
            </DialogContent>
        </Dialog>
    );
}
