'use client';

// No '@/' imports (G3). 默认物理参数沿用 proto/mx.js 的 bindSheet / paint / pickSnap：
// 半屏 54%、全展 84%、顶部橡皮筋 0.22、甩动阈值 0.55px/ms、投影 140ms、暗幕上限 0.42、
// 底部 64px 裙边（-bottom-16 + pb-16 + 高度 +4rem），吸附 420ms / 关闭 300ms 走 enter 曲线。
import { useCallback, useEffect, useRef, useState } from 'react';
import type { PointerEvent as ReactPointerEvent, ReactElement, ReactNode } from 'react';
import * as DialogPrimitive from '@radix-ui/react-dialog';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

/** 全展：内容占视口 84%，即 y = H * (1 - 0.84)。 */
const FULL_RATIO = 0.84;
/** 半屏：内容占视口 54%，即 y = H * (1 - 0.54)。 */
const HALF_RATIO = 0.54;
const FULL_ONLY_RATIO = 0.92;
/** 向上越界的橡皮筋阻尼。 */
const RUBBER = 0.22;
/** 甩动速度阈值（px/ms）。 */
const FLICK = 0.55;
/** 暗幕不透明度上限，按可见高度实时插值。 */
const SCRIM_MAX = 0.42;
/** 吸附回弹 / 关闭时长。 */
const SNAP_MS = 420;
const CLOSE_MS = 300;
/** 向下甩动关闭要求已经离开全展位 36px 以上，避免误关。 */
const FLICK_GAP = 36;
/** 速度投影时长：y + vy * 140 取最近一档。 */
const FLICK_PROJECT = 140;
/** dt 夹紧下限，防高刷屏出现除零跳变。 */
const MIN_DT = 8;

type Snap = 'full' | 'half' | 'closed';

const reducedMotion = () => typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
const entryOffset = (H: number) => reducedMotion() ? 0 : H * (1 - FULL_ONLY_RATIO);

/** 从 computed style 的 matrix 读当前 translateY：抓手中途可打断，不跳位。 */
const translateYOf = (el: HTMLElement | null) => {
    if (!el) return 0;
    const matrix = window.getComputedStyle(el).transform;
    if (!matrix || matrix === 'none') return 0;
    const parts = /matrix(3d)?\(([^)]+)\)/.exec(matrix);
    if (!parts) return 0;
    const values = parts[2].split(',').map(Number);
    return parts[1] ? values[13] : values[5];
};

type DragState = {
    startY: number;
    startClientY: number;
    lastY: number;
    lastT: number;
    vy: number;
    y: number;
};

export function BottomSheet({ open, onOpenChange, title, description, children, className, fullOnly = false }: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    title?: ReactNode;
    description?: ReactNode;
    children: ReactNode;
    className?: string;
    fullOnly?: boolean;
}): ReactElement {
    const openSnap = fullOnly ? 'full' : 'half';
    const fullRatio = fullOnly ? FULL_ONLY_RATIO : FULL_RATIO;
    const yFor = useCallback((snap: Snap, H: number) =>
        snap === 'closed' ? H : H * (1 - (snap === 'full' ? fullRatio : HALF_RATIO)), [fullRatio]);
    const sheetRef = useRef<HTMLDivElement | null>(null);
    const headerRef = useRef<HTMLDivElement | null>(null);
    const mountedRef = useRef(false);
    const closeTimer = useRef<number | null>(null);
    const dragRef = useRef<DragState | null>(null);
    const snapRef = useRef<Snap>(openSnap);
    const [mounted, setMounted] = useState(false);
    const [height, setHeight] = useState(0);
    const [y, setY] = useState(0);
    const [dragging, setDragging] = useState(false);
    const [visibleHeight, setVisibleHeight] = useState(0);
    const [headerHeight, setHeaderHeight] = useState(0);
    const [motion, setMotion] = useState({ animate: false, dur: 0 });

    const paint = useCallback((nextY: number, animate: boolean, ms: number) => {
        setMotion({ animate, dur: animate ? (reducedMotion() ? 1 : ms) : 0 });
        setY(nextY);
    }, []);

    const stopTimer = useCallback(() => {
        if (closeTimer.current !== null) {
            window.clearTimeout(closeTimer.current);
            closeTimer.current = null;
        }
    }, []);

    const close = useCallback((notify: boolean) => {
        stopTimer();
        const H = window.innerHeight;
        dragRef.current = null;
        snapRef.current = 'closed';
        setHeight(H);
        setDragging(false);
        setVisibleHeight(0);
        const duration = fullOnly ? 200 : CLOSE_MS;
        paint(fullOnly ? translateYOf(sheetRef.current) + entryOffset(H) : H, true, duration);
        closeTimer.current = window.setTimeout(() => {
            closeTimer.current = null;
            mountedRef.current = false;
            setMounted(false);
            if (notify) onOpenChange(false);
        }, reducedMotion() ? 1 : duration);
    }, [fullOnly, onOpenChange, paint, stopTimer]);

    const closeRef = useRef(close);
    useEffect(() => {
        closeRef.current = close;
    }, [close]);

    const settle = useCallback((snap: Snap, H: number) => {
        const target = yFor(snap, H);
        snapRef.current = snap;
        paint(target, true, fullOnly ? 280 : SNAP_MS);
        setVisibleHeight(Math.round(H - target));
    }, [fullOnly, paint, yFor]);

    // 单档抽屉从全展位下方短距离淡入；默认仍从屏外滑到半屏。
    useEffect(() => {
        if (open) {
            stopTimer();
            const H = window.innerHeight;
            dragRef.current = null;
            snapRef.current = openSnap;
            mountedRef.current = true;
            setDragging(false);
            setHeight(H);
            setMotion({ animate: false, dur: 0 });
            setY(fullOnly ? yFor(openSnap, H) + entryOffset(H) : H);
            setVisibleHeight(0);
            setMounted(true);
            const raf = window.requestAnimationFrame(() => {
                // 强制一次样式计算，让"无过渡挂载"的那一帧真的落地，否则进场过渡会被合并掉。
                if (sheetRef.current) void sheetRef.current.offsetHeight;
                const nextH = window.innerHeight;
                const target = yFor(openSnap, nextH);
                setHeight(nextH);
                paint(target, true, fullOnly ? 240 : SNAP_MS);
                setVisibleHeight(Math.round(nextH - target));
            });
            return () => window.cancelAnimationFrame(raf);
        }
        if (mountedRef.current) closeRef.current(false);
        return undefined;
    }, [open, openSnap, fullOnly, paint, stopTimer, yFor]);

    useEffect(() => {
        if (!mounted) return;
        const onResize = () => {
            const H = window.innerHeight;
            const target = yFor(snapRef.current, H);
            setHeight(H);
            setMotion({ animate: false, dur: 0 });
            setY(target);
            setVisibleHeight(Math.round(H - target));
        };
        window.addEventListener('resize', onResize);
        return () => window.removeEventListener('resize', onResize);
    }, [mounted, yFor]);

    useEffect(() => () => {
        if (closeTimer.current !== null) window.clearTimeout(closeTimer.current);
    }, []);

    // 内容区可视高度必须扣掉抓手 + 标题区，否则半屏位最后一段永远滚不到。
    useEffect(() => {
        const header = headerRef.current;
        if (header) setHeaderHeight(header.offsetHeight);
    }, [mounted, visibleHeight]);

    const onHandlePointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
        if (dragRef.current || (fullOnly && (e.target as Element).closest('button'))) return;
        stopTimer();
        const H = window.innerHeight;
        const startY = translateYOf(sheetRef.current) || yFor(snapRef.current, H);
        dragRef.current = { startY, startClientY: e.clientY, lastY: startY, lastT: performance.now(), vy: 0, y: startY };
        setHeight(H);
        setDragging(true);
        setMotion({ animate: false, dur: 0 });
        setY(startY);
        try {
            e.currentTarget.setPointerCapture(e.pointerId);
        } catch {
            // 合成指针事件没有活动指针，捕获失败不影响后续 pointermove。
        }
    };

    const onHandlePointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
        const drag = dragRef.current;
        if (!drag) return;
        const H = height || window.innerHeight;
        const fullY = yFor('full', H);
        const raw = drag.startY + (e.clientY - drag.startClientY);
        // 越过全展位往上继续拉是橡皮筋，避免整张抽屉被甩出屏幕。
        const next = raw < fullY ? fullY - (fullY - raw) * RUBBER : raw;
        const now = performance.now();
        const dt = Math.max(MIN_DT, now - drag.lastT);
        drag.vy = (next - drag.lastY) / dt;
        drag.lastY = next;
        drag.lastT = now;
        drag.y = next;
        setY(next);
    };

    const onHandlePointerUp = () => {
        const drag = dragRef.current;
        if (!drag) return;
        dragRef.current = null;
        setDragging(false);
        const H = window.innerHeight;
        setHeight(H);
        const fullY = yFor('full', H);
        if (drag.vy > FLICK && drag.y > fullY + FLICK_GAP) {
            close(true);
            return;
        }
        if (drag.vy < -FLICK) {
            settle('full', H);
            return;
        }
        const projected = drag.y + drag.vy * FLICK_PROJECT;
        const snaps: Snap[] = fullOnly ? ['full', 'closed'] : ['full', 'half', 'closed'];
        const nearest = snaps.reduce(
            (best, snap) => (Math.abs(projected - yFor(snap, H)) < Math.abs(projected - yFor(best, H)) ? snap : best),
            'full' as Snap
        );
        if (nearest === 'closed') close(true);
        else settle(nearest, H);
    };

    const halfY = height * (1 - HALF_RATIO);
    const visible = visibleHeight > 0;
    const panelHeight = fullOnly ? Math.round(height * FULL_ONLY_RATIO) : visibleHeight;
    const scrimOpacity = fullOnly ? (visible ? SCRIM_MAX : 0)
        : height > 0 ? Math.max(0, Math.min(1, (height - y) / (height - halfY))) * SCRIM_MAX : 0;
    const easing = fullOnly && !visible ? 'var(--motion-exit-ease)' : 'var(--motion-enter-ease)';
    const timing = `${motion.dur}ms ${easing}`;
    const sheetTransition = motion.animate ? `transform ${timing}${fullOnly ? `, opacity ${timing}` : ''}` : 'none';
    const scrimTransition = !motion.animate ? 'none'
        : fullOnly ? `opacity ${Math.min(180, motion.dur)}ms ease-out` : `opacity ${timing}`;

    return (
        <DialogPrimitive.Root open={mounted} onOpenChange={(next) => { if (!next) close(true); }}>
            <DialogPrimitive.Portal>
                <DialogPrimitive.Overlay
                    data-slot="bottom-sheet-overlay"
                    className="fixed inset-0 z-[var(--z-overlay)] bg-black"
                    style={{ opacity: scrimOpacity, transition: scrimTransition }}
                />
                <DialogPrimitive.Content
                    ref={sheetRef}
                    data-slot="bottom-sheet"
                    data-dragging={dragging ? 'true' : 'false'}
                    onPointerDownOutside={(e) => {
                        // 抽屉内部开出来的下拉/浮层不算"点外部"，否则一选就关抽屉。
                        const hit = (e.target as Element | null)?.closest?.('[data-morphing-dialog-ignore-outside], [data-slot="select-content"], [data-slot="popover-content"]');
                        if (hit) e.preventDefault();
                    }}
                    onInteractOutside={(e) => {
                        const hit = (e.target as Element | null)?.closest?.('[data-morphing-dialog-ignore-outside], [data-slot="select-content"], [data-slot="popover-content"]');
                        if (hit) e.preventDefault();
                    }}
                    {...(description ? {} : { 'aria-describedby': undefined })}
                    className={join(
                        'fixed inset-x-0 -bottom-16 z-[var(--z-dialog)] flex h-[calc(100dvh+4rem)] flex-col rounded-t-3xl bg-card pb-16 shadow-[0_-1px_0_0_var(--border)] outline-none touch-none will-change-transform',
                        className
                    )}
                    style={{
                        transform: `translate3d(0,${Math.round(y)}px,0)`,
                        opacity: fullOnly ? Number(visible) : undefined,
                        transition: sheetTransition,
                    }}
                >
                    <div
                        ref={headerRef}
                        className="shrink-0 cursor-grab touch-none select-none"
                        onPointerDown={onHandlePointerDown}
                        onPointerMove={onHandlePointerMove}
                        onPointerUp={onHandlePointerUp}
                        onPointerCancel={onHandlePointerUp}
                    >
                        <div className="flex h-7 items-center justify-center">
                            <i className="block h-1 w-9 rounded-full bg-border" />
                        </div>
                        {title
                            ? <DialogPrimitive.Title className="px-4 text-base font-semibold">{title}</DialogPrimitive.Title>
                            : <DialogPrimitive.Title className="sr-only" />}
                        {description
                            ? <DialogPrimitive.Description className="px-4 text-sm text-muted-foreground">{description}</DialogPrimitive.Description>
                            : null}
                    </div>
                    <div
                        className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 pb-4"
                        style={panelHeight > 0 ? { maxHeight: `${Math.max(0, panelHeight - headerHeight)}px` } : undefined}
                    >
                        {children}
                    </div>
                </DialogPrimitive.Content>
            </DialogPrimitive.Portal>
        </DialogPrimitive.Root>
    );
}
