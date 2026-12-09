'use client';


// 详情快照的纯逻辑（同 id 不覆盖、关闭保留、换条才换），node 测试直接跑真模块。
import { MediaTaskPanel } from './MediaTaskPanel';
import { LiveTab } from './LiveTab';
import { RotateCw, ScrollText, Video } from 'lucide-react';
import { PageWrapper } from '@/components/common/PageWrapper';
import { cn } from '@/lib/utils';

import { useLogPageState } from './use-log-page-state';
import { useLogPageControls } from './use-log-page-controls';
import { renderLogRequestPage } from './log-request-page';

// 请求日志 / 图片·视频任务共用的高度契约：页面根是 flex 列 + h-full + min-h-0，切换条保持自身高度，
// 视图吃剩余高度。PageWrapper 会给每个直属子项再套一层真实 motion.div，所以 [&>*] 变体必须把那层包装
// 也变成「可收缩 + 末项 flex 列 + flex-1」；末项若不是 flex 列，里面的面板拿不到确定高度，只能按内容撑高。
const LOG_TAB_SHELL_CLASS = 'box-border flex h-full min-h-0 min-w-0 flex-col gap-3 overflow-hidden rounded-t-3xl [&>*]:min-h-0 [&>*]:min-w-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:min-w-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col';

// 实时标签的载体：确定高度的 plain flex shell，不经过 PageWrapper。
// PageWrapper 会给每个直属子项包一层 motion.div 且带 layout —— 实时标签里是逐行实测高度的虚拟列表，
// 那层布局动画每次切换标签都会和测量抢同一帧，行位置与滚动位置跟着抖。这里只用普通元素：
// 外壳固定 h-full + min-h-0 + flex-col，切换条 shrink-0，LiveTab 拿 flex-1 + min-h-0 的确定高度，
// 于是 LiveTab 里那唯一一个原生纵滚容器才量得到可视高度（iOS 上「滚不动」就是这链断了）。
const LIVE_TAB_SHELL_CLASS = 'box-border flex h-full min-h-0 min-w-0 flex-col gap-3 overflow-hidden rounded-t-3xl';

export function Log() {
    const page = useLogPageState();
    const controls = useLogPageControls(page);
    const state = { ...page, ...controls };
    const { t, logPanel, setLogPanel } = state;
    // 分类切换器。两个视图共用同一个元素，避免两份定义各自漂移。
    // 手机：三等分、每个 tab 48px（占满一行，块高正好 48px，p-0 不再额外加高）；
    // 桌面（md=768px 起，跟 shell 侧边栏同一个断点）：退回紧凑分段控件（p-1 + h-8）。
    const logPanelSwitcher = (
        <div
            role="tablist"
            aria-label="日志分类"
            className="grid w-full auto-cols-fr grid-cols-3 flex-none shrink-0 items-center gap-1 self-start rounded-lg bg-muted/60 p-0 md:inline-flex md:w-auto md:p-1"
        >
            {([
                { id: 'live' as const, label: t('tabs.live'), Icon: RotateCw },
                { id: 'requests' as const, label: t('tabs.requests'), Icon: ScrollText },
                { id: 'tasks' as const, label: t('tabs.tasks'), Icon: Video },
            ]).map(({ id, label, Icon }) => (
                <button
                    key={id}
                    type="button"
                    role="tab"
                    aria-selected={logPanel === id}
                    onClick={() => setLogPanel(id)}
                    className={cn(
                        'inline-flex h-12 min-w-0 items-center justify-center gap-2 rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-8 md:gap-2 md:px-3',
                        logPanel === id
                            ? 'bg-background text-foreground shadow-sm'
                            : 'text-muted-foreground hover:bg-background/60 hover:text-foreground'
                    )}
                >
                    <Icon className="size-3.5" />
                    {label}
                </button>
            ))}
        </div>
    );

    // 三个标签各有自己的数据与筛选维度（实时=在途请求、任务=图片/视频、请求日志=已落库日志），
    // 早返回放在所有 hook 之后：三种视图下 hook 顺序一致。
    // 实时标签绕开 PageWrapper 的逐子 motion.div layout（理由见 LIVE_TAB_SHELL_CLASS），
    // 任务/请求日志两个标签的包装与行为一个字没动。
    if (logPanel === 'live') {
        return (
            <div className={LIVE_TAB_SHELL_CLASS}>
                {logPanelSwitcher}
                <LiveTab />
            </div>
        );
    }
    if (logPanel === 'tasks') {
        return (
            <PageWrapper className={LOG_TAB_SHELL_CLASS}>
                {logPanelSwitcher}
                <MediaTaskPanel />
            </PageWrapper>
        );
    }

    return renderLogRequestPage(state, logPanelSwitcher);
}
