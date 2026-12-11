'use client';

// 策略范围选择器（Redact / 提示词规则 / 风控审查共用一份）：
//   分段条（gateway: off / global / channels；rule: all / custom）→ 插槽 → 整方案矩阵 →
//   可折叠的高级精准配置（整方案 / 整渠道 / 方案内渠道 × 包含 / 排除）→ 一行实时摘要 →
//   「包含被排除盖完」的琥珀提示 → 残留引用行（查表加载完后才出现）。
//
// 纯 props 驱动：不取数、不写设置、不套外层卡片（调用方提供唯一的 D3 表面，这里只用留白、
// 字重与一条暖发丝分隔）。rule 模式永远不发 off：进来是 off 就显示成 custom，切走也不回头。
// 词条、矩阵文案、高级面板文案都可整体覆盖，risk-audit 用它保住原有 riskAudit 措辞。

import { useMemo, useState, type ReactNode } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronRight } from 'lucide-react';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { cn } from '@/lib/utils';
import { PlanMatrixGrid, matrixCopyFor, type PlanMatrixCopy } from './PlanMatrixGrid';
import { ScopeSide, advancedCopyFor, type PlanChannelScopeCopy } from './ScopeSide';
import {
    clearPolicyScopeOrphans, findPolicyScopeOrphans, normalizePolicyScope, policyScopeSummaryText,
    scopeExcludeTargets, scopeFullyExcluded, scopeTargets, withScopeExcludeTargets, withScopeTargets,
    type PolicyScope, type PolicyScopeAllows, type PolicyScopeMode, type ScopeChannel,
    type ScopePlan, type ScopeRefKind, type ScopeTranslate,
} from './scope-logic';

/** gateway：off / global / channels；rule：all / custom（永远不发 off）。 */
export type PlanChannelScopeMode = 'gateway' | 'rule';

/** 分段条文案覆盖：gateway 用 off / global / channels，rule 用 all / custom。 */
export type ScopeModeLabels = { off?: string; global?: string; channels?: string; all?: string; custom?: string };

type PickerSegment = 'off' | 'global' | 'channels' | 'all' | 'custom';

export type PlanChannelScopePickerProps = {
    mode: PlanChannelScopeMode;
    value: PolicyScope;
    onChange: (next: PolicyScope) => void;
    plans: ScopePlan[];
    channels: ScopeChannel[];
    /** 两套查表都加载完：只有为 true 才显示「N 个残留目标」清理行。 */
    lookupsReady?: boolean;
    disabled?: boolean;
    /** 高级面板的包含侧提供哪几组（缺省三种都给：plan / channel / combo）；排除侧始终给全三组。 */
    includeKinds?: ScopeRefKind[];
    /** 可替换的「会不会处理」判定（提示词规则等不同包含语义）：缺省是后端口径。 */
    allows?: PolicyScopeAllows;
    /** 实时摘要覆盖（risk-audit 传自己的 preview 文本）。 */
    summary?: string;
    /** 分段条正下方的插槽（提示词规则放 include_no_plan 开关）。 */
    extra?: ReactNode;
    modeLabels?: ScopeModeLabels;
    /** 词条来源：缺省 policyScope 命名空间（risk-audit 传 riskAudit 的 t）。 */
    translate?: ScopeTranslate;
    /** 矩阵文案覆盖（risk-audit 传自己的 MATRIX_COPY）。 */
    matrixCopy?: PlanMatrixCopy;
    /** 高级面板 / 芯片 / 残留行文案覆盖（risk-audit 传自己的 riskAudit 措辞）。 */
    copy?: PlanChannelScopeCopy;
    className?: string;
};

export function PlanChannelScopePicker({
    mode, value, onChange, plans, channels, lookupsReady = false, disabled = false, includeKinds, allows,
    summary, extra, modeLabels, translate, matrixCopy, copy, className,
}: PlanChannelScopePickerProps) {
    const t = useTranslations('policyScope');
    const text: ScopeTranslate = translate ?? t;
    const labels = copy ?? advancedCopyFor(text);
    const matrixLabels = matrixCopy ?? matrixCopyFor(text);
    const normalized = useMemo(() => normalizePolicyScope(value), [value]);
    const lookups = useMemo(() => ({ plans, channels }), [plans, channels]);
    const kinds: ScopeRefKind[] = includeKinds ?? ['plan', 'channel', 'combo'];
    // 排除侧永远提供全三组：排除是「少处理一点」的安全网，不应该跟着包含侧的裁剪一起消失。
    const excludeKinds: ScopeRefKind[] = ['plan', 'channel', 'combo'];
    const scope = normalized.scope;
    const includes = scopeTargets(normalized);
    const excludes = scopeExcludeTargets(normalized);
    const includeCount = includes.plan_ids.length + includes.channel_ids.length + includes.plan_channels.length;
    const excludeCount = excludes.plan_ids.length + excludes.channel_ids.length + excludes.plan_channels.length;
    const sideSummary = scope === 'channels' ? `+${includeCount} / −${excludeCount}` : `−${excludeCount}`;
    const driver: PickerSegment = mode === 'rule' ? (scope === 'global' ? 'all' : 'custom') : scope;
    const options: { value: PickerSegment; label: string }[] = mode === 'rule'
        ? [
            { value: 'all', label: modeLabels?.all ?? t('modes.all') },
            { value: 'custom', label: modeLabels?.custom ?? t('modes.custom') },
        ]
        : [
            { value: 'off', label: modeLabels?.off ?? t('modes.off') },
            { value: 'global', label: modeLabels?.global ?? t('modes.global') },
            { value: 'channels', label: modeLabels?.channels ?? t('modes.channels') },
        ];
    const changeMode = (next: PickerSegment) => {
        const resolved: PolicyScopeMode = next === 'all' ? 'global' : next === 'custom' ? 'channels' : next;
        onChange({ ...normalized, scope: resolved });
    };
    // 一个方案都查不到时矩阵是空的：高级面板这时要自己打开，别让人对着空区域猜。
    const wantOpen = scope === 'channels' && plans.length === 0;
    const [open, setOpen] = useState(wantOpen);
    const [seenWantOpen, setSeenWantOpen] = useState(wantOpen);
    if (seenWantOpen !== wantOpen) {
        setSeenWantOpen(wantOpen);
        if (wantOpen) setOpen(true);
    }
    const orphans = lookupsReady ? findPolicyScopeOrphans(normalized, lookups) : null;

    return (
        <div data-slot="policy-scope-picker" data-disabled={disabled ? 'true' : undefined} inert={disabled}
            className={cn('min-w-0 max-w-full', disabled && 'opacity-60', className)}>
            <Seg
                value={driver}
                onChange={changeMode}
                glide
                className="w-full"
                itemClassName="min-w-0 flex-1 whitespace-normal text-center leading-5"
                options={options}
            />
            {extra}

            {scope !== 'off' ? (
                <>
                    <PlanMatrixGrid value={normalized} onChange={onChange} plans={plans} channels={channels}
                        copy={matrixLabels} allows={allows} />
                    <section className="mt-4 min-w-0 max-w-full">
                        <button type="button" aria-expanded={open} onClick={() => setOpen((current) => !current)}
                            className="flex min-h-10 w-full min-w-0 max-w-full items-center gap-2 text-left text-xs font-medium leading-5 text-foreground max-sm:min-h-11">
                            <span className="min-w-0 flex-1 break-words">{labels.title}</span>
                            <span className="min-w-0 max-w-[60%] shrink truncate rounded-full bg-raised px-2 py-0.5 text-[11px] font-normal tabular-nums text-muted-foreground shadow-raised">{sideSummary}</span>
                            <ChevronRight
                                aria-hidden="true"
                                className={cn(
                                    'size-4 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none',
                                    open ? 'rotate-90 duration-[280ms] ease-enter' : 'duration-[180ms] ease-exit',
                                )}
                            />
                        </button>
                        <div
                            data-open={open ? 'true' : 'false'}
                            className="grid grid-rows-[0fr] transition-[grid-template-rows] duration-[180ms] ease-exit data-[open=true]:grid-rows-[1fr] data-[open=true]:duration-[280ms] data-[open=true]:ease-enter motion-reduce:transition-none"
                        >
                            <div className="min-h-0 overflow-hidden" inert={!open}>
                                <div className="grid min-w-0 max-w-full grid-cols-4 gap-4 pt-4 md:grid-cols-8 lg:grid-cols-12">
                                    {scope === 'channels' && kinds.length > 0 ? (
                                        <ScopeSide
                                            tone="included"
                                            className="col-span-4 min-w-0 md:col-span-4 lg:col-span-6"
                                            targets={includes}
                                            excluded={excludes}
                                            onChange={(next) => onChange(withScopeTargets(normalized, next))}
                                            lookups={lookups}
                                            copy={labels}
                                            translate={text}
                                            kinds={kinds}
                                            disabled={disabled}
                                        />
                                    ) : null}
                                    <ScopeSide
                                        tone="excluded"
                                        // 全站模式没有包含栏：排除栏独占整行，不留空栏，也不画分隔线。
                                        divided={scope === 'channels' && kinds.length > 0}
                                        className={scope === 'channels' && kinds.length > 0
                                            ? 'col-span-4 min-w-0 md:col-span-4 lg:col-span-6'
                                            : 'col-span-4 min-w-0 md:col-span-8 lg:col-span-12'}
                                        targets={excludes}
                                        excluded={null}
                                        onChange={(next) => onChange(withScopeExcludeTargets(normalized, next))}
                                        lookups={lookups}
                                        copy={labels}
                                        translate={text}
                                        kinds={excludeKinds}
                                        disabled={disabled}
                                    />
                                </div>
                            </div>
                        </div>
                    </section>
                </>
            ) : null}

            <p className="mt-4 min-w-0 max-w-full break-words text-xs leading-5 text-foreground">
                {summary ?? policyScopeSummaryText(text, normalized, lookups)}
            </p>
            {scopeFullyExcluded(normalized) ? (
                <p role="status" className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                    {text('scope.previewExcludedAll')}
                </p>
            ) : null}
            {orphans && orphans.count > 0 ? (
                <div className="mt-2 flex min-w-0 max-w-full flex-wrap items-center gap-2 text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                    <span className="min-w-0 break-words">{labels.orphans(orphans.count)}</span>
                    <button type="button" onClick={() => onChange(clearPolicyScopeOrphans(normalized, lookups))}
                        className="inline-flex min-h-8 items-center rounded-full border border-raised-border bg-raised px-2 py-1 font-medium text-foreground shadow-raised transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring max-sm:min-h-11">
                        {labels.orphansClear}
                    </button>
                </div>
            ) : null}
        </div>
    );
}
