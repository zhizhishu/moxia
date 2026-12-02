'use client';

import { TriangleAlert, CircleHelp, Check, ChevronRight, Loader2 } from 'lucide-react';
import { useLogAnomalies, useAuditJobs, type AuditJob } from '@/api/endpoints/model-audit';
import { toast } from '@/components/common/Toast';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { Switch } from '@/components/ui/switch';
import { useSettingList, useSetSetting, SettingKey } from '@/api/endpoints/setting';

import { headline, windowDays } from './page-model';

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
        <div className="ml-6 flex items-center justify-between gap-2 rounded-lg bg-muted/40 px-2 py-1.5 text-[11px] text-muted-foreground">
            <span className="min-w-0">{random ? '随机出题：每次换语言和措辞，防被认出' : '固定题：对照用，题目公开'}</span>
            <Switch checked={random} onCheckedChange={toggle} disabled={setSetting.isPending} aria-label="指纹随机出题" />
        </div>
    );
}

export function PassiveProbeCard({ onOpenFindings }: { onOpenFindings?: () => void } = {}) {
    const { data: settings } = useSettingList();
    const { data: logAnomalies } = useLogAnomalies();
    const setSetting = useSetSetting();
    const enabled = settings?.find((s) => s.key === SettingKey.LogPassiveProbeEnabled)?.value !== 'false';
    const probeN = (logAnomalies?.probe_findings ?? []).length + (logAnomalies?.findings ?? []).length;
    const days = windowDays(logAnomalies?.window_hours);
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
        <div className="rounded-3xl border border-border bg-card p-5">
            <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                    <p className="flex items-center gap-1.5 text-sm font-semibold text-foreground">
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
                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                        不额外花请求，只看平时转发留下的线索（用量对不上、上游自报的模型名）。
                    </p>
                </div>
                <Switch checked={enabled} onCheckedChange={toggle} disabled={setSetting.isPending} />
            </div>
            {enabled && logAnomalies?.too_few_samples && (
                <p className="mt-2 rounded-xl bg-muted/50 px-3 py-2 text-xs text-muted-foreground">
                    近 {days} 天调用太少，暂时看不出问题
                </p>
            )}
            {enabled && !logAnomalies?.too_few_samples && probeN > 0 && (
                <button
                    type="button"
                    onClick={onOpenFindings}
                    className="mt-2 flex w-full items-center justify-between rounded-xl bg-amber-500/10 px-3 py-2 text-left text-xs text-amber-800 dark:text-amber-300"
                >
                    <span>⚠ 近 {days} 天发现 {probeN} 处用量对不上</span>
                            <ChevronRight className="size-4" />
                </button>
            )}
        </div>
    );
}

function recentJobLabel(job: AuditJob): { title: string; sub: string; status: string; tone: 'ok' | 'warn' | 'ref' | 'run' } {
    const running = job.status === 'running' || job.status === 'queued';
    if (running) {
        return {
            title: `${job.channel_name || '渠道'} · 全部 ${job.total} 个`,
            sub: '',
            status: `${job.finished}/${job.total}`,
            tone: 'run',
        };
    }
    const model = job.single_model || (job.total > 1 ? `${job.total} 个模型` : '检测');
    const headline = job.plain_headline || '';
    let tone: 'ok' | 'warn' | 'ref' = 'ok';
    let status = headline || '已完成';
    if (/可疑|复核/.test(headline) || job.single_verdict === 'medium' || job.single_verdict === 'high') {
        tone = 'warn';
        status = headline.includes('可疑') ? '有可疑点' : (headline || '有可疑点');
    } else if (/不够|没测成|失败|没法判断/.test(headline) || job.single_status === 'failed' || job.single_verdict === 'unknown') {
        tone = 'ref';
        status = /不够|没法判断/.test(headline) ? '数据不够' : (headline || '没测成');
    } else if (/没发现|正常/.test(headline) || job.single_verdict === 'none' || job.single_verdict === 'low') {
        tone = 'ok';
        status = '没发现问题';
    }
    const when = job.report_at || job.ended_at || job.created_at;
    let whenLabel = '';
    if (when) {
        const d = new Date(when);
        const now = new Date();
        const sameDay = d.toDateString() === now.toDateString();
        whenLabel = sameDay
            ? d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
            : '昨天';
    }
    return {
        title: model,
        sub: [job.channel_name, whenLabel].filter(Boolean).join(' · '),
        status,
        tone,
    };
}

export function RecentAudits({ onOpenAll, onOpenJob }: { onOpenAll: () => void; onOpenJob?: (jobId: number) => void }) {
    const { data: jobs } = useAuditJobs(8);
    const items = (jobs ?? []).slice(0, 4);
    if (items.length === 0) return null;
    return (
        <section className="rounded-3xl border border-border bg-card p-5">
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
            <ul className="mt-3 space-y-1">
                {items.map((job) => {
                    const row = recentJobLabel(job);
                    const pct = job.total > 0 ? Math.min(100, Math.round((job.finished / job.total) * 100)) : 0;
                    return (
                        <li key={job.id} className="flex items-center gap-2.5 rounded-xl px-2 py-2">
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
                                <p className={cn('truncate text-sm', job.single_model && 'font-mono text-[13px]')}>{row.title}</p>
                                {row.tone === 'run' ? (
                                    <div className="mt-1 h-1 overflow-hidden rounded-full bg-muted">
                                        <div className="h-full rounded-full bg-primary" style={{ width: `${pct}%` }} />
                                    </div>
                                ) : (
                                    <p className="truncate text-xs text-muted-foreground">{row.sub}</p>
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
