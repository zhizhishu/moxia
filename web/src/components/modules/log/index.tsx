'use client';

import type { CSSProperties } from 'react';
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

// 三个分类标签的单一事实来源：顺序、图标、文案键。切换器与视图分发都读这一份。
const LOG_PANELS = [
    { id: 'live' as const, key: 'tabs.live', Icon: RotateCw },
    { id: 'requests' as const, key: 'tabs.requests', Icon: ScrollText },
    { id: 'tasks' as const, key: 'tabs.tasks', Icon: Video },
];

export function Log() {
    const page = useLogPageState();
    const controls = useLogPageControls(page);
    const state = { ...page, ...controls };
    const { t, logPanel, setLogPanel } = state;
    // 分类切换器。三个视图共用同一个元素，避免多份定义各自漂移。
    // D3 seg-glide：等分列 + 单块滑动 pill（纯 CSS 变量位移，不量 DOM）。pill 宽度按
    // (100% - 2*pad)/n 算，所以列之间不能留 gap，padding 必须与 --seg-pad 对齐（p-1 = 4px）。
    // 手机每个 tab 48px 高、三等分满宽（44px 热区）；md 起同一条 8 栅高的紧凑分段。
    const logPanelSwitcher = (
        <div
            role="tablist"
            aria-label="日志分类"
            data-slot="seg-glide"
            style={{ '--seg-n': LOG_PANELS.length, '--seg-i': Math.max(0, LOG_PANELS.findIndex((panel) => panel.id === logPanel)), '--seg-radius': '0.5rem' } as CSSProperties}
            className="relative grid w-full auto-cols-fr grid-cols-3 flex-none shrink-0 items-center self-start rounded-xl bg-muted p-1 md:w-auto"
        >
            <span aria-hidden="true" data-seg-pill="" />
            {LOG_PANELS.map(({ id, key, Icon }) => (
                <button
                    key={id}
                    type="button"
                    role="tab"
                    aria-selected={logPanel === id}
                    onClick={() => setLogPanel(id)}
                    className={cn(
                        'inline-flex h-12 min-w-0 items-center justify-center gap-2 rounded-lg px-2 text-xs font-medium whitespace-nowrap transition-colors md:h-8 md:px-3',
                        logPanel === id
                            ? 'text-foreground'
                            : 'text-muted-foreground hover:text-foreground'
                    )}
                >
                    <Icon className="size-3.5" />
                    {t(key)}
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
