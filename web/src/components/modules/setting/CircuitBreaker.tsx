'use client';

import { useMemo } from 'react';
import { Zap, Hash, Timer, TimerOff, HelpCircle, ListFilter, Radar, ChevronDown, ChevronUp, Loader2 } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { SettingKey } from '@/api/endpoints/setting';
import {
    parseRequestAuditConfig,
    requestAuditSaveIssue,
    serializeRequestAuditConfig,
    REQUEST_AUDIT_SETTING_KEY,
} from '@/api/endpoints/request-audit';
import { toast } from '@/components/common/Toast';
import { useNavStore } from '@/components/modules/navbar/nav-store';
import { ErrorRulesEditor } from './ErrorRulesEditor';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { useCircuitBreaker } from './circuit-breaker/useCircuitBreaker';

export function SettingCircuitBreaker() {
    const {
        t, setSetting,
        threshold, setThreshold, initialThreshold,
        cooldown, setCooldown, initialCooldown,
        maxCooldown, setMaxCooldown, initialMaxCooldown,
        rules, setRules, policyKeywords, setPolicyKeywords, auditConfig, setAuditConfig, auditRevision, setAuditRevision,
        probeOpen, setProbeOpen, probeEnabled, setProbeEnabled, initialProbeEnabled,
        probeDailyCap, setProbeDailyCap, initialProbeDailyCap,
        probeChannelCap, setProbeChannelCap, initialProbeChannelCap,
        probeMaxFailures, setProbeMaxFailures, initialProbeMaxFailures,
        probeEmbeddings, setProbeEmbeddings, initialProbeEmbeddings,
        handleSave, handleProbeSwitch, saveProbeNumber,
        handleSaveRules, handleSavePolicyKeywords,
        probeTotals, probeUsageNumbers, probeUsageWidth, probeSummary,
    } = useCircuitBreaker();
    const setActiveItem = useNavStore((state) => state.setActiveItem);
    const audit = useMemo(() => parseRequestAuditConfig(auditConfig), [auditConfig]);

    const handleAuditSwitch = (checked: boolean) => {
        if (setSetting.isPending || checked === audit.config.enabled) return;
        if (audit.error) {
            toast.error(t('saveFailed'));
            return;
        }
        const nextConfig = { ...audit.config, enabled: checked };
        // 与 risk-audit 页同一个保存闸门：开总开关前必须至少有一种完整审查方法，
        // 不能靠这里把半填配置静默写上去。
        const issue = requestAuditSaveIssue(nextConfig);
        if (issue) {
            toast.error(t('saveFailed'));
            return;
        }
        // parse -> serialize 会原样带回 text/row 保留天数等页面不渲染的字段，
        // 移除 JSON 编辑器后仍不能把它们写丢。
        const value = serializeRequestAuditConfig(nextConfig);
        setSetting.mutate({ key: REQUEST_AUDIT_SETTING_KEY, value, expected_revision: auditRevision }, {
            onSuccess: (saved) => {
                setAuditRevision(saved?.revision);
                setAuditConfig(value);
                toast.success(t('saved'));
            },
            onError: (error) => {
                const message = error instanceof Error ? error.message : String(error);
                toast.error(message || t('saveFailed'));
            },
        });
    };

    return (
        <div className="rounded-3xl border border-border bg-card p-4 sm:p-6 space-y-5">
            <h2 className="text-lg font-bold text-card-foreground flex items-center gap-2">
                <Zap className="h-5 w-5" />
                {t('circuitBreaker.title')}
                <TooltipProvider>
                    <Tooltip>
                        <TooltipTrigger asChild>
                            <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                        </TooltipTrigger>
                        <TooltipContent>
                            {t('circuitBreaker.hint')}
                        </TooltipContent>
                    </Tooltip>
                </TooltipProvider>
            </h2>

            {/* 熔断触发阈值 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Hash className="h-5 w-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('circuitBreaker.threshold.label')}</span>
                </div>
                <Input
                    type="number"
                    value={threshold}
                    onChange={(e) => setThreshold(e.target.value)}
                    onBlur={() => handleSave(SettingKey.CircuitBreakerThreshold, threshold, initialThreshold.current)}
                    placeholder={t('circuitBreaker.threshold.placeholder')}
                    className="w-32 shrink-0 rounded-xl"
                />
            </div>

            {/* 基础冷却时间 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Timer className="h-5 w-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('circuitBreaker.cooldown.label')}</span>
                </div>
                <Input
                    type="number"
                    value={cooldown}
                    onChange={(e) => setCooldown(e.target.value)}
                    onBlur={() => handleSave(SettingKey.CircuitBreakerCooldown, cooldown, initialCooldown.current)}
                    placeholder={t('circuitBreaker.cooldown.placeholder')}
                    className="w-32 shrink-0 rounded-xl"
                />
            </div>

            {/* 最大冷却时间 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <TimerOff className="h-5 w-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('circuitBreaker.maxCooldown.label')}</span>
                </div>
                <Input
                    type="number"
                    value={maxCooldown}
                    onChange={(e) => setMaxCooldown(e.target.value)}
                    onBlur={() => handleSave(SettingKey.CircuitBreakerMaxCooldown, maxCooldown, initialMaxCooldown.current)}
                    placeholder={t('circuitBreaker.maxCooldown.placeholder')}
                    className="w-32 shrink-0 rounded-xl"
                />
            </div>

            {/* 错误规则：状态码/关键字 → 按模型/key/渠道立即冷却 */}
            <div className="space-y-2">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex items-center gap-3">
                        <ListFilter className="h-5 w-5 text-muted-foreground" />
                        <span className="text-sm font-medium" title={t('circuitBreaker.rules.hint')}>{t('circuitBreaker.rules.label')}</span>
                    </div>
                    <Button size="sm" variant="outline" className="rounded-xl" onClick={handleSaveRules} disabled={setSetting.isPending}>
                        {setSetting.isPending && <Loader2 className="size-4 animate-spin motion-reduce:animate-none" />}
                        <span data-slot="state-stack"><span data-state-label="">{t('circuitBreaker.rules.save')}</span></span>
                    </Button>
                </div>
                <ErrorRulesEditor value={rules} onChange={setRules} disabled={setSetting.isPending} />
                <details className="text-xs text-muted-foreground">
                    <summary className="cursor-pointer list-none" title={t('circuitBreaker.rules.builtinHint')}>{t('circuitBreaker.rules.builtinTitle')} (11)</summary>
                    <p className="mt-1 font-mono break-words">cyber_policy, cyber_policy_violation, bio_policy, misalignment_policy_violation, content_policy_violation, image_content_policy_violation, content_policy, safety_policy, safety, context_length_exceeded, invalid_prompt</p>
                </details>

                {/* 风控追加词：内置词表之外的自定义补充，逗号分隔，存 relay_content_policy_keywords */}
                <div className="space-y-2 rounded-2xl bg-surface-region p-4" data-slot="region">
                    <div className="flex items-center justify-between gap-4">
                        <span className="text-sm font-medium" title={t('circuitBreaker.rules.policyKeywordsHint')}>{t('circuitBreaker.rules.policyKeywordsLabel')}</span>
                        <Button size="sm" variant="outline" className="rounded-xl" onClick={handleSavePolicyKeywords} disabled={setSetting.isPending}>
                            {setSetting.isPending && <Loader2 className="size-4 animate-spin motion-reduce:animate-none" />}
                            <span data-slot="state-stack"><span data-state-label="">{t('circuitBreaker.rules.save')}</span></span>
                        </Button>
                    </div>
                    <Input
                        value={policyKeywords}
                        onChange={(e) => setPolicyKeywords(e.target.value)}
                        placeholder={t('circuitBreaker.rules.policyKeywordsPh')}
                        aria-label={t('circuitBreaker.rules.policyKeywordsLabel')}
                        className="rounded-xl font-mono text-xs"
                    />
                </div>
            </div>

            {/* 上游前风控审查（request_audit）：本页只留开关与入口，完整配置在 risk-audit 页。 */}
            <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="flex items-center gap-2 text-sm font-medium">
                        {t('circuitBreaker.audit.label')}
                        <TooltipProvider>
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                </TooltipTrigger>
                                <TooltipContent>
                                    {t('circuitBreaker.audit.hint')}
                                </TooltipContent>
                            </Tooltip>
                        </TooltipProvider>
                    </span>
                    <div className="flex shrink-0 items-center gap-2">
                        <Switch
                            checked={audit.config.enabled}
                            onCheckedChange={handleAuditSwitch}
                            disabled={setSetting.isPending}
                            aria-label={t('circuitBreaker.audit.label')}
                        />
                        <Button
                            size="sm"
                            variant="outline"
                            className="rounded-xl"
                            onClick={() => setActiveItem('risk-audit')}
                        >
                            {t('circuitBreaker.audit.openPage')}
                        </Button>
                    </div>
                </div>
                <p className="text-xs text-muted-foreground">{t('circuitBreaker.audit.summary')}</p>
            </div>

            {/* 主动探测（P3）：整块可折叠，标题行就是摘要（开关状态 + 今日已用/上限）。 */}
            <div className="rounded-2xl bg-surface-region" data-slot="region">
                <button
                    type="button"
                    data-compact="true"
                    onClick={() => setProbeOpen((open) => !open)}
                    aria-expanded={probeOpen}
                    aria-label={t('circuitBreaker.probe.title')}
                    className="flex w-full min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-2xl px-3 py-2 text-left transition-colors hover:bg-muted/40 max-sm:min-h-11"
                >
                    <Radar className="size-4 shrink-0 text-muted-foreground" />
                    <span className="min-w-0 text-sm font-medium">{t('circuitBreaker.probe.title')}</span>
                    <span
                        className="min-w-0 flex-1 truncate text-xs text-muted-foreground sm:text-right"
                        data-probe-summary
                    >
                        {probeSummary}
                    </span>
                    {probeOpen
                        ? <ChevronUp className="size-4 shrink-0 text-muted-foreground" />
                        : <ChevronDown className="size-4 shrink-0 text-muted-foreground" />}
                </button>

                {probeOpen && (
                    <div className="space-y-4 border-t border-border/60 px-3 pb-3 pt-3">
                        {/* 总开关 */}
                        <div className="flex items-start justify-between gap-4">
                            <div className="min-w-0 space-y-1">
                                <div className="text-sm font-medium">{t('circuitBreaker.probe.master.label')}</div>
                                <p className="text-xs leading-5 text-muted-foreground">{t('circuitBreaker.probe.master.hint')}</p>
                            </div>
                            <Switch
                                checked={probeEnabled === 'true'}
                                onCheckedChange={(checked) => handleProbeSwitch(SettingKey.CircuitProbeEnabled, checked, initialProbeEnabled, setProbeEnabled)}
                                aria-label={t('circuitBreaker.probe.master.label')}
                                className="shrink-0"
                            />
                        </div>

                        {/* 全站每日上限 */}
                        <div className="flex items-center justify-between gap-4">
                            <div className="min-w-0 space-y-1">
                                <div className="text-sm font-medium">{t('circuitBreaker.probe.dailyCap.label')}</div>
                                <p className="text-xs leading-5 text-muted-foreground">{t('circuitBreaker.probe.dailyCap.hint')}</p>
                            </div>
                            <Input
                                type="number"
                                min={0}
                                value={probeDailyCap}
                                onChange={(e) => setProbeDailyCap(e.target.value)}
                                onBlur={() => saveProbeNumber(SettingKey.CircuitProbeDailyCap, probeDailyCap, initialProbeDailyCap, setProbeDailyCap)}
                                placeholder={t('circuitBreaker.probe.dailyCap.placeholder')}
                                aria-label={t('circuitBreaker.probe.dailyCap.label')}
                                className="w-28 shrink-0 rounded-xl"
                            />
                        </div>

                        {/* 单渠道每日上限 */}
                        <div className="flex items-center justify-between gap-4">
                            <div className="min-w-0 space-y-1">
                                <div className="text-sm font-medium">{t('circuitBreaker.probe.channelCap.label')}</div>
                                <p className="text-xs leading-5 text-muted-foreground">{t('circuitBreaker.probe.channelCap.hint')}</p>
                            </div>
                            <Input
                                type="number"
                                min={0}
                                value={probeChannelCap}
                                onChange={(e) => setProbeChannelCap(e.target.value)}
                                onBlur={() => saveProbeNumber(SettingKey.CircuitProbeChannelDailyCap, probeChannelCap, initialProbeChannelCap, setProbeChannelCap)}
                                placeholder={t('circuitBreaker.probe.channelCap.placeholder')}
                                aria-label={t('circuitBreaker.probe.channelCap.label')}
                                className="w-28 shrink-0 rounded-xl"
                            />
                        </div>

                        {/* 连续失败停手 */}
                        <div className="flex items-center justify-between gap-4">
                            <div className="min-w-0 space-y-1">
                                <div className="text-sm font-medium">{t('circuitBreaker.probe.maxFailures.label')}</div>
                                <p className="text-xs leading-5 text-muted-foreground">{t('circuitBreaker.probe.maxFailures.hint')}</p>
                            </div>
                            <Input
                                type="number"
                                min={0}
                                value={probeMaxFailures}
                                onChange={(e) => setProbeMaxFailures(e.target.value)}
                                onBlur={() => saveProbeNumber(SettingKey.CircuitProbeMaxConsecutiveFailures, probeMaxFailures, initialProbeMaxFailures, setProbeMaxFailures)}
                                placeholder={t('circuitBreaker.probe.maxFailures.placeholder')}
                                aria-label={t('circuitBreaker.probe.maxFailures.label')}
                                className="w-28 shrink-0 rounded-xl"
                            />
                        </div>

                        {/* 向量（embeddings）也探：不打开的话嵌入模型永远不会被探 */}
                        <div className="flex items-start justify-between gap-4">
                            <div className="min-w-0 space-y-1">
                                <div className="text-sm font-medium">{t('circuitBreaker.probe.embeddings.label')}</div>
                                <p className="text-xs leading-5 text-muted-foreground">{t('circuitBreaker.probe.embeddings.hint')}</p>
                            </div>
                            <Switch
                                checked={probeEmbeddings === 'true'}
                                onCheckedChange={(checked) => handleProbeSwitch(SettingKey.CircuitProbeEmbeddingsEnabled, checked, initialProbeEmbeddings, setProbeEmbeddings)}
                                aria-label={t('circuitBreaker.probe.embeddings.label')}
                                className="shrink-0"
                            />
                        </div>

                        <div className="space-y-1 rounded-xl bg-surface-region p-3 text-xs leading-6 text-muted-foreground" data-slot="region">
                            <p><span className="font-medium text-card-foreground">{t('circuitBreaker.probe.note.whenTitle')}</span>{t('circuitBreaker.probe.note.when')}</p>
                            <p><span className="font-medium text-card-foreground">{t('circuitBreaker.probe.note.whatTitle')}</span>{t('circuitBreaker.probe.note.what')}</p>
                            <p><span className="font-medium text-card-foreground">{t('circuitBreaker.probe.note.skipTitle')}</span>{t('circuitBreaker.probe.note.skip')}</p>
                        </div>

                        {/* 今日已用：分母优先用后端给的 cap，拿不到才回落到设置里的上限。 */}
                        <div className="space-y-2">
                            <div className="flex items-center justify-between gap-2">
                                <span className="text-sm font-medium">{t('circuitBreaker.probe.usedToday')}</span>
                                <span className="font-mono text-sm tabular-nums" data-probe-usage>{probeUsageNumbers}</span>
                            </div>
                            <div className="h-2 overflow-hidden rounded-full bg-muted" role="presentation">
                                <div className="h-full rounded-full bg-primary" style={{ width: `${probeUsageWidth}%` }} />
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5">
                                <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-xs text-emerald-700 dark:text-emerald-300">
                                    {t('circuitBreaker.probe.recovered', { count: probeTotals.recovered })}
                                </span>
                                <span className="rounded-full bg-red-500/15 px-2 py-0.5 text-xs text-red-700 dark:text-red-300">
                                    {t('circuitBreaker.probe.failed', { count: probeTotals.failed })}
                                </span>
                                <span className="rounded-full bg-muted px-2 py-0.5 text-xs text-muted-foreground">
                                    {t('circuitBreaker.probe.skipped', { count: probeTotals.skipped })}
                                </span>
                            </div>
                        </div>
                    </div>
                )}
            </div>
        </div>
    );
}
