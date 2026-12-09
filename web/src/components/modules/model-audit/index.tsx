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
        <section className="rounded-3xl border border-border bg-card p-4 sm:p-5">
                <h3 className="text-sm font-semibold">定时体检</h3>
                <p className="mt-0.5 mb-3 text-xs leading-5 text-muted-foreground">后台按天抽查，花的是每日检测额度；关着时什么都不发。</p>
                <BackgroundAuditPanel />
            </section>
        </>
    );
    // 顶部三段切换是手机上的主要操作：三个等宽格子各占 1/3，任务数量再长也挤不动
    // 标题（标签不收缩、徽标自己截断）。桌面上收成一行紧凑的横排。
    const tabButton = (id: 'test' | 'tasks' | 'pelican', label: string, badge?: string) => (
        <button
            key={id}
            type="button"
            onClick={() => setTab(id)}
            aria-pressed={tab === id}
            className={cn(
                'flex min-h-11 min-w-0 items-center justify-center gap-1 rounded-xl px-2 py-1 text-sm transition-colors md:min-h-9 md:px-3',
                tab === id ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:bg-muted',
            )}
        >
            <span className="shrink-0 whitespace-nowrap">{label}</span>
            {badge && (
                <span className={cn('min-w-0 truncate rounded-full px-1.5 py-px text-[10px] font-medium', tab === id ? 'bg-white/20' : 'bg-primary/15 text-primary')}>
                    {badge}
                </span>
            )}
        </button>
    );

    return (
        <PageWrapper className="h-full min-h-0 min-w-0 max-w-full space-y-3 overflow-x-clip overflow-y-auto overscroll-contain rounded-t-3xl pb-[calc(var(--mobile-nav-height)+1rem)] md:space-y-4 md:pb-4">
            {/* 顶栏已有「检测」标题，这里只留副标题 + 三栏切换。 */}
            <div className="flex min-w-0 flex-col gap-2 px-1 md:flex-row md:items-center md:justify-between">
                <p className="min-w-0 text-sm text-muted-foreground md:flex-1">
                    看看渠道给你的模型，是不是它说的那个。
                </p>
                <div className="grid w-full min-w-0 grid-cols-3 gap-1 rounded-2xl border border-border bg-card p-1 md:flex md:w-auto md:shrink-0">
                    {tabButton('test', '检测')}
                    {tabButton('tasks', '任务', activeJobCount > 0 ? `${activeJobCount} 个在跑` : undefined)}
                    {tabButton('pelican', '鹈鹕测试')}
                </div>
            </div>
            {tab === 'tasks' && <TasksView onOpenReport={openStoredReport} focusJobId={focusJobId} />}
            {tab === 'pelican' && <PelicanTest channels={channels} />}

            {tab === 'test' && (
            <>
            {/* 真 4/8/12 列：手机 4 列（参数、报告、侧卡各占整行），平板 8 列，
                桌面 12 列里参数占 5、右边结果/侧卡占 7（≈现在的 440px : 其余）。
                参数表单只挂一份，不再手机/桌面各渲染一遍。 */}
            <div className="grid min-w-0 grid-cols-4 items-start gap-3 md:grid-cols-8 md:gap-4 lg:grid-cols-12">
                <div className="col-span-4 min-w-0 max-w-full md:col-span-8 lg:col-span-5">{renderParams()}</div>
                {/* 有报告才展示结果面板；空闲时桌面右侧放最近检测 + 日常监测 + 定时体检。
                    手机始终能在报告下面看到侧卡（桌面有报告时侧卡让位）。 */}
                {pageState !== 'idle' ? (
                <>
                <div className="col-span-4 min-w-0 max-w-full md:col-span-8 lg:col-span-7">{renderAuditReport(state)}</div>
                <div className="col-span-4 min-w-0 max-w-full space-y-3 md:hidden">{sideCards}</div>
                </>
                ) : (
                <div className="col-span-4 min-w-0 max-w-full space-y-3 md:col-span-8 md:space-y-4 lg:col-span-7">{sideCards}</div>
                )}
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
                            <div key={`${key}-${index}`} className="grid min-w-0 grid-cols-1 gap-1 rounded-xl bg-muted/40 px-3 py-2 sm:grid-cols-[96px_1fr] sm:gap-3">
                                <dt className="min-w-0 text-xs text-muted-foreground [overflow-wrap:anywhere]">{key}</dt>
                                <dd className="min-w-0 break-all">{value}</dd>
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
