'use client';

import { useVirtualizer } from '@tanstack/react-virtual';
import type { ReactNode, SyntheticEvent } from 'react';
import type { RequestState } from '@/api/endpoints/log';

// 在途行的虚拟列表（Track 18）：只有「在途 > LIVE_VIRTUAL_THRESHOLD 且视口 ref 已就绪」时
// 才由 LiveActivityPanel 挂上；小样本与首帧走自然流（不测量、不抖）。
// 视口不是它自己的——宿主 LiveTab 那唯一一个原生纵滚容器通过 scrollElement 传进来，
// 所以整页始终只有一个滚动主人，虚拟行和状态条/chips/筛选格在同一个滚动内容里。
//
// scrollMargin 是宿主量出来的「列表起点距视口内容顶部」的偏移：上面的状态条 / 生效 chips /
// 桌面筛选格 / 救援行都会动态变高，偏移跟着重算，行位置一律 translateY(start - scrollMargin)，
// 不需要外部再同步一份偏移量，也不会出现「筛选一换行、行就整体错位」。

/** 超过这个在途数量才虚拟化：80 条以内自然流排版最稳，也省掉一轮测量。 */
export const LIVE_VIRTUAL_THRESHOLD = 80;
/** 行高估值（真实高度由 measureElement 实测覆盖）：details 展开的行会更高。 */
export const LIVE_ROW_ESTIMATE_SIZE = 56;
/** 上下各多渲染几行，快速滚动不露白。 */
export const LIVE_ROW_OVERSCAN = 6;

export interface LiveVirtualRowsProps {
    states: RequestState[];
    /** LiveTab 的唯一滚动视口；ref 未就绪时宿主不会挂本组件（保持自然流）。 */
    scrollElement: HTMLElement | null;
    /** 列表起点相对视口内容顶部的偏移（宿主量的 offsetTop）。 */
    scrollMargin: number;
    /** 行渲染体；第二个参数交给行内的原生 details 当 onToggle（只用来重测本行高度）。 */
    renderRow: (state: RequestState, onToggle?: (event: SyntheticEvent<HTMLDetailsElement>) => void) => ReactNode;
}

const ROW_CONTAINER_STYLE = { position: 'absolute', top: 0, left: 0, width: '100%' } as const;

export function LiveVirtualRows({ states, scrollElement, scrollMargin, renderRow }: LiveVirtualRowsProps) {
    // React Compiler 的自动 memo 会把滚动过程中的旧 props 快照重放出来（行位置依赖 ref 实测），
    // 这里显式退出编译期 memo，保住 measureElement 的即时性。
    'use no memo';
    const rowVirtualizer = useVirtualizer({
        count: states.length,
        getScrollElement: () => scrollElement,
        estimateSize: () => LIVE_ROW_ESTIMATE_SIZE,
        overscan: LIVE_ROW_OVERSCAN,
        scrollMargin,
        // 用行 id 而不是下标当 key：在途集合增删/重排后同一行的 DOM 不能被换掉，
        // 否则展开中的 details 会被结构变化顶回去。
        getItemKey: (index) => states[index]?.id ?? index,
    });

    // 展开/收起会改变行高，虚拟器必须知道新尺寸：回调交给真正的原生 <details>（onToggle），
    // 再从事件目标向上找已测量的 wrapper —— 只重测这一行，ref/data-index/getItemKey/同滚宿主都不动；
    // 平铺分支不传这个回调（自然流不需要重测）。
    const measureToggledRow = (event: SyntheticEvent<HTMLDetailsElement>) => {
        const wrapper = event.currentTarget.closest<HTMLDivElement>('[data-index]');
        if (wrapper) rowVirtualizer.measureElement(wrapper);
    };

    return (
        <div data-live-virtual className="relative w-full" style={{ height: rowVirtualizer.getTotalSize() }}>
            {rowVirtualizer.getVirtualItems().map((virtualRow) => {
                const state = states[virtualRow.index];
                if (!state) return null;
                return (
                    <div
                        key={virtualRow.key}
                        data-index={virtualRow.index}
                        ref={rowVirtualizer.measureElement}
                        // 行间距做成 wrapper 自己的内边距：它会算进实测高度，虚拟位置才对得上；
                        // 用 margin 的话 measureElement 不计入，卡片会互相压住。
                        className="pb-2"
                        style={{ ...ROW_CONTAINER_STYLE, transform: `translateY(${virtualRow.start - scrollMargin}px)` }}
                    >
                        {renderRow(state, measureToggledRow)}
                    </div>
                );
            })}
        </div>
    );
}
