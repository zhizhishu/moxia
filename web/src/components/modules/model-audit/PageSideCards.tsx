'use client';

import { TriangleAlert, CircleHelp, Check, ChevronRight, Loader2 } from 'lucide-react';
import { useLogAnomalies, useAuditJobs } from '@/api/endpoints/model-audit';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import { Switch } from '@/components/ui/switch';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';

import { windowDays } from './page-model';
import { recentJobLabel } from './recent-audit-label';
import { anomalyFocus, anomalyFocusLabel } from './anomaly-summary';

export function FingerprintPromptToggle() {
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();
    const random = settings?.find((s) => s.key === SettingKey.ModelAuditFingerprintRandomPrompts)?.value !== 'false';
    const toggle = (next: boolean) =>
        setSetting.mutate(
            { key: SettingKey.ModelAuditFingerprintRandomPrompts, value: next ? 'true' : 'false' },
            {
                onSuccess: () => toast.success(next ? '指纹改为随机出题' : '指纹改为固定题（对照）'),
                onError: (e) => toast.error('保存失败', { description: e instanceof Error ? e.message : String(e) }),
            },
        );
    return (
        <div className="ml-6 flex min-w-0 items-center justify-between gap-2 rounded-lg bg-raised px-2 py-1.5 text-[11px] text-muted-foreground shadow-raised">
            <span className="min-w-0 break-words">{random ? '随机出题：每次换语言和措辞，防被认出' : '固定题：对照用，题目公开'}</span>
            <Switch checked={random} onCheckedChange={toggle} disabled={setSetting.isPending} aria-label="指纹随机出题" />
        </div>
    );
}

export function PassiveProbeCard({ onOpenFindings }: { onOpenFindings: (model: string, days: number) => void }) {
    const { data: settings } = useSettingList();
    const { data: logAnomalies } = useLogAnomalies();
    const setSetting = useSetSetting();
    const enabled = settings?.find((s) => s.key === SettingKey.LogPassiveProbeEnabled)?.value !== 'false';
    const focus = anomalyFocus(logAnomalies?.probe_findings, logAnomalies?.findings);
    const days = windowDays(logAnomalies?.window_hours);
    const focusLabel = focus ? anomalyFocusLabel(focus, days) : '';
    const focusModel = focus?.model ?? '';
    const disclaimer =
        logAnomalies?.disclaimer
        || '检查结果提供参考，不等同模型真实性证明。输出塌陷、延迟变形、回显不符都只是线索。';

    const toggle = (next: boolean) =>
        setSetting.mutate(
            { key: SettingKey.LogPassiveProbeEnabled, value: next ? 'true' : 'false' },
            {
                onSuccess: () => toast.success(next ? '日常监测已开启' : '日常监测已关闭'),
                onError: (e) =>
                    toast.error('保存失败', {
                        description: e instanceof Error ? e.message : String(e),
                    }),
            }
        );

    return (
        // 手机：卡片里的按钮（含「跳到日志」这类主要操作）统一 44px 命中区；
        // 桌面密度不变。只在本地容器生效，别的路由和桌面样式都不受影响。
        <div className="rounded-3xl border border-border bg-card p-4 max-sm:[&_button]:min-h-11 sm:p-5">
            <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                    <p className="flex min-w-0 flex-wrap items-center gap-1.5 text-sm font-semibold text-foreground">
                        日常监测
                        <span className="rounded-full bg-primary/12 px-1.5 py-px text-[10px] font-medium text-primary">免费 · {enabled ? '开着' : '关着'}</span>
                        <span
                            className="cursor-help text-muted-foreground/80"
                            title={disclaimer}
                            aria-label={disclaimer}
                        >
                            ⓘ
                        </span>
                    </p>
                </div>
                <Switch checked={enabled} onCheckedChange={toggle} disabled={setSetting.isPending} />
            </div>
            {enabled && logAnomalies?.too_few_samples && (
                <p data-slot="region" className="mt-2 rounded-2xl bg-surface-region px-3 py-2 text-xs text-muted-foreground">
                    近 {days} 天调用太少，暂时看不出问题
                </p>
            )}
            {enabled && !logAnomalies?.too_few_samples && focus && (
                <button
                    type="button"
                    onClick={() => onOpenFindings(focusModel, days)}
                    className="mt-2 flex w-full min-w-0 items-center justify-between gap-2 rounded-xl bg-amber-500/10 px-3 py-2 text-left text-xs text-amber-800 dark:text-amber-300"
                >
                    <span className="min-w-0 break-words">{focusLabel}</span>
                    <ChevronRight className="size-4 shrink-0" />
                </button>
            )}
        </div>
    );
}

export function RecentAudits({ onOpenAll, onOpenJob }: { onOpenAll: () => void; onOpenJob?: (jobId: number) => void }) {
    const { data: jobs } = useAuditJobs(8);
    const items = (jobs ?? []).slice(0, 4);
    if (items.length === 0) return null;
    return (
        <section className="rounded-3xl border border-border bg-card p-4 max-sm:[&_button]:min-h-11 sm:p-5">
            <div className="flex items-center justify-between">
                <h3 className="text-sm font-semibold">最近检测</h3>
                <button
                    type="button"
                    onClick={onOpenAll}
                    className="flex items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
                >
                    全部记录
                    <ChevronRight className="size-3.5" />
                </button>
            </div>
            <ul data-slot="reveal-rows" className="mt-3 space-y-1">
                {items.map((job, index) => {
                    const row = recentJobLabel(job);
                    const pct = job.total > 0 ? Math.min(100, Math.round((job.finished / job.total) * 100)) : 0;
                    return (
                        <li
                            key={job.id}
                            style={{ animationDelay: `${Math.min(index, 8) * 30}ms` }}
                            className="flex min-w-0 animate-[reveal-in_240ms_var(--motion-enter-ease)_backwards] items-center gap-2 rounded-xl px-2 py-2 motion-reduce:animate-none"
                        >
                            <span className={cn(
                                'flex size-6 shrink-0 items-center justify-center rounded-full',
                                row.tone === 'ok' && 'bg-primary/15 text-primary',
                                row.tone === 'warn' && 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
                                row.tone === 'ref' && 'bg-muted text-muted-foreground',
                                row.tone === 'run' && 'bg-primary/10 text-primary',
                            )}>
                                {row.tone === 'run' && <Loader2 className="size-3.5 animate-spin" />}
                                {row.tone === 'ok' && <Check className="size-3.5" />}
                                {row.tone === 'warn' && <TriangleAlert className="size-3.5" />}
                                {row.tone === 'ref' && <CircleHelp className="size-3.5" />}
                            </span>
                            <div className="min-w-0 flex-1">
                                {/* 标题里经常就是真实模型名 / hlwy 件名：手机整行换行显示全称，
                                    不截断（截断会把「是不是同一个模型」这件事直接抹掉）。 */}
                                <p className={cn('break-all text-sm', job.single_model && 'font-mono text-[13px]')}>{row.title}</p>
                                {row.tone === 'run' ? (
                                    <div className="mt-1 h-1 overflow-hidden rounded-full bg-muted">
                                        <div className="h-full rounded-full bg-primary" style={{ width: `${pct}%` }} />
                                    </div>
                                ) : (
                                    <p className="break-all text-xs text-muted-foreground">{row.sub}</p>
                                )}
                            </div>
                            <span className={cn(
                                'shrink-0 text-xs',
                                row.tone === 'ok' && 'text-primary',
                                row.tone === 'warn' && 'text-amber-700 dark:text-amber-300',
                                row.tone === 'ref' && 'text-muted-foreground',
                                row.tone === 'run' && 'text-muted-foreground',
                            )}>
                                {row.status}
                            </span>
                            {onOpenJob && row.tone !== 'run' && (
                                <button
                                    type="button"
                                    onClick={() => onOpenJob(job.id)}
                                    className="flex shrink-0 items-center text-xs font-medium text-primary hover:underline"
                                >
                                    报告
                                <ChevronRight className="size-3" />
                                </button>
                            )}
                        </li>
                    );
                })}
            </ul>
        </section>
    );
}
