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

    // 视频任务视图有自己的查询与筛选（和请求日志的过滤维度完全不同，硬塞进同一套
    // 筛选栏只会互相污染）。早返回放在所有 hook 之后：两种视图下 hook 顺序一致。
    // 实时 / 图片·视频任务两个标签都有自己的数据与筛选（和请求日志完全不同维度），
    // 早返回放在所有 hook 之后：三种视图下 hook 顺序一致。
    if (logPanel === 'live') {
        return (
        // 与请求日志页同一套顶部/列表高度契约：PageWrapper 会为每个直属子项加一层真实
        // motion.div，顶部块（分类标签）shrink-0 保住高度，面板拿剩余空间。
            <PageWrapper className="box-border flex h-full min-h-0 flex-col gap-3 overflow-hidden rounded-t-3xl [&>*]:min-h-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col">
                {logPanelSwitcher}
                <LiveTab />
            </PageWrapper>
        );
    }
    if (logPanel === 'tasks') {
        return (
        // 任务面板同理：标签条固定高度，面板吃掉剩余高度。
            <PageWrapper className="box-border flex h-full min-h-0 flex-col gap-3 overflow-hidden rounded-t-3xl [&>*]:min-h-0 [&>*]:shrink-0 [&>*:last-child]:flex [&>*:last-child]:min-h-0 [&>*:last-child]:flex-1 [&>*:last-child]:flex-col">
                {logPanelSwitcher}
                <MediaTaskPanel />
            </PageWrapper>
        );
    }

    return renderLogRequestPage(state, logPanelSwitcher);
}
