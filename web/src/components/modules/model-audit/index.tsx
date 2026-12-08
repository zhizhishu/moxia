'use client';

import { MessageSquareQuote } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { toast } from '@/components/common/Toast';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle,
} from '@/components/ui/dialog';
import { cn } from '@/lib/utils';
import { TasksView } from './TasksView';
import { PelicanTest } from './PelicanTest';

import { evidencePairs } from './page-model';
import { RecentAudits, PassiveProbeCard } from './PageSideCards';
import { useAuditPageState } from './use-audit-page-state';
import { useAuditReportView } from './use-audit-report-view';
import { useAuditPageActions } from './use-audit-page-actions';
import { renderAuditParams } from './audit-params';
import { renderAuditReport } from './audit-report-view';
import { BackgroundAuditPanel } from './BackgroundAuditPanel';

export function ModelAudit() {
    const page = useAuditPageState();
    const view = useAuditReportView(page);
    const actions = useAuditPageActions({ ...page, ...view });
    const state = { ...page, ...view, ...actions };
    const { isLoading, activeJobCount, channels, tab, setTab, pageState, openRow, setOpenRow, focusJobId, openStoredReport, openRecentReport } = state;
    const renderParams = () => renderAuditParams(state);
    // 日常监测的「用量对不上」点进去要真的到对应日志：把模型 + 窗口天数交给日志页筛选。
    // 日志页的筛选 store 只在点这一下时用得到，按需加载，不让检测页首屏背包。
    const openFindings = (model: string, days: number) => {
        void import('./anomaly-links')
            .then((module) => module.openAnomalyLogs(model, days))
            .catch(() => toast.warning('打开异常日志失败，请到「日志」页按模型筛选'));
    };
    const sideCards = (
        <>
            <RecentAudits onOpenAll={() => setTab('tasks')} onOpenJob={openRecentReport} />
            <PassiveProbeCard onOpenFindings={openFindings} />
        <section className="rounded-3xl border border-border bg-card p-5">
                <h3 className="text-sm font-semibold">定时体检</h3>
                <p className="mt-0.5 mb-3 text-xs leading-5 text-muted-foreground">后台按天抽查，花的是每日检测额度；关着时什么都不发。</p>
                <BackgroundAuditPanel />
            </section>
        </>
    );
    // 顶部三段切换是手机上的主要操作：不再用 data-compact 跳过全局 44px 触控底线。
    const tabButton = (id: 'test' | 'tasks' | 'pelican', label: string, badge?: string) => (
        <button
            key={id}
            type="button"
            onClick={() => setTab(id)}
            aria-pressed={tab === id}
            className={cn(
                'flex min-h-11 items-center gap-1.5 rounded-xl px-3 py-1 text-sm transition-colors md:min-h-9',
                tab === id ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:bg-muted',
            )}
        >
            {label}
            {badge && (
                <span className={cn('rounded-full px-1.5 py-px text-[10px] font-medium', tab === id ? 'bg-white/20' : 'bg-primary/15 text-primary')}>
                    {badge}
                </span>
            )}
        </button>
    );

    return (
        <PageWrapper className="h-full min-h-0 space-y-3 overflow-y-auto overscroll-contain rounded-t-3xl pb-[calc(var(--mobile-nav-height)+1rem)] md:space-y-4 md:pb-4">
            {/* 顶栏已有「检测」标题，这里只留副标题 + 三栏切换。 */}
            <div className="flex flex-wrap items-center justify-between gap-2 px-1">
                <p className="min-w-0 flex-1 text-sm text-muted-foreground">
                    看看渠道给你的模型，是不是它说的那个。
                </p>
                <div className="flex shrink-0 gap-1 rounded-2xl border border-border bg-card p-1">
                    {tabButton('test', '检测')}
                    {tabButton('tasks', '任务', activeJobCount > 0 ? `${activeJobCount} 个在跑` : undefined)}
                    {tabButton('pelican', '鹈鹕测试')}
                </div>
            </div>
            {tab === 'tasks' && <TasksView onOpenReport={openStoredReport} focusJobId={focusJobId} />}
            {tab === 'pelican' && <PelicanTest channels={channels} />}

            {tab === 'test' && (
            <>
            {/* 手机：单列（参数在上，最近检测/日常监测/定时体检在下）。 */}
            <div className="md:hidden">{renderParams()}</div>
            <div className="flex min-h-0 flex-col gap-4 md:flex-row">
                <div className="hidden md:block md:w-[min(100%,440px)] md:shrink-0">{renderParams()}</div>
                {/* 有报告才展示结果面板；空闲时桌面右侧放最近检测 + 日常监测 + 定时体检。 */}
                {pageState !== 'idle' ? (
                renderAuditReport(state)
                ) : (
                <div className="hidden min-w-0 flex-1 flex-col gap-4 md:flex">
                    {sideCards}
                </div>
                )}
            </div>
            <div className="grid gap-4 md:hidden">
                {sideCards}
            </div>

            {isLoading && (
                <p className="px-1 text-xs text-muted-foreground">正在读取渠道列表…</p>
            )}
            <Dialog open={!!openRow} onOpenChange={(open) => { if (!open) setOpenRow(null); }}>
                <DialogContent className="max-w-lg">
                    <DialogHeader>
                        <DialogTitle className="flex items-center gap-2">
                            <MessageSquareQuote className="size-4" />
                            {openRow?.meta.name}
                        </DialogTitle>
                        <DialogDescription>{openRow?.meta.desc} · {openRow?.meta.hint}</DialogDescription>
                    </DialogHeader>
                    <dl className="grid gap-2 text-sm">
                        {(openRow ? evidencePairs(openRow) : []).map(([key, value], index) => (
                            <div key={`${key}-${index}`} className="grid grid-cols-[96px_1fr] gap-3 rounded-xl bg-muted/40 px-3 py-2">
                                <dt className="text-xs text-muted-foreground">{key}</dt>
                                <dd className="break-all">{value}</dd>
                            </div>
                        ))}
                    </dl>
                </DialogContent>
            </Dialog>
            </>
            )}
        </PageWrapper>
    );
}
