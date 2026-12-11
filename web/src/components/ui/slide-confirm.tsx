'use client';

// No '@/' imports (G3). 物理参数一比一照 proto/mx.js 的 bindSlide + proto/mx.css 的 .mx-slide*：
// 阈值 0.88、净行程 clientWidth - thumb - 8、拖动零过渡、未过阈值 280ms 回弹、底字 1 - r*1.8。
import { useCallback, useRef, useState } from 'react';
import type { KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactElement } from 'react';
import { Check, ChevronsRight } from 'lucide-react';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

/** 松手结算阈值：走完 88% 净行程才算确认，剩下 12% 留给误触回弹。 */
const THRESHOLD = 0.88;
/** 未过阈值的回弹 / 确认后的归位时长（减弱动态下由 motion-reduce:duration-[1ms] 压到 1ms）。 */
const SETTLE_CLASS = 'transition-[transform,opacity] duration-[280ms] ease-enter motion-reduce:duration-[1ms]';

export function SlideConfirm({ label, confirmedLabel, onConfirm, disabled, className }: {
    label: string;
    confirmedLabel?: string;
    onConfirm: () => void | Promise<void>;
    disabled?: boolean;
    className?: string;
}): ReactElement {
    const trackRef = useRef<HTMLDivElement | null>(null);
    const thumbRef = useRef<HTMLDivElement | null>(null);
    const startRef = useRef({ x: 0, travel: 1 });
    const draggingRef = useRef(false);
    const ratioRef = useRef(0);
    const [ratio, setRatio] = useState(0);
    const [travel, setTravel] = useState(1);
    const [dragging, setDragging] = useState(false);
    const [confirmed, setConfirmed] = useState(false);

    const applyRatio = useCallback((next: number) => {
        ratioRef.current = next;
        setRatio(next);
    }, []);

    // 净行程：轨道宽 - 拇指宽 - 两侧各 4px 的留白；measure 只在事件里跑，避免渲染期读 DOM。
    const measure = useCallback(() => {
        const track = trackRef.current;
        const thumb = thumbRef.current;
        const width = track && thumb ? Math.max(1, track.clientWidth - thumb.offsetWidth - 8) : 1;
        setTravel(width);
        return width;
    }, []);

    const confirm = useCallback(async () => {
        setConfirmed(true);
        applyRatio(1);
        try {
            await onConfirm();
        } catch {
            // onConfirm 失败就复位到 0 允许重试，异常本身不再二次吞掉其它逻辑。
            setConfirmed(false);
            applyRatio(0);
        }
    }, [applyRatio, onConfirm]);

    const onPointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
        if (disabled || confirmed || draggingRef.current) return;
        const width = measure();
        startRef.current = { x: e.clientX, travel: width };
        draggingRef.current = true;
        setDragging(true);
        try {
            e.currentTarget.setPointerCapture(e.pointerId);
        } catch {
            // 合成指针事件没有活动指针，捕获失败不影响后续 pointermove。
        }
    };

    const onPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
        if (!draggingRef.current) return;
        const start = startRef.current;
        applyRatio(Math.min(1, Math.max(0, (e.clientX - start.x) / start.travel)));
    };

    const onPointerUp = () => {
        if (!draggingRef.current) return;
        draggingRef.current = false;
        setDragging(false);
        if (ratioRef.current >= THRESHOLD) void confirm();
        else applyRatio(0);
    };

    const onKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
        if (disabled || confirmed) return;
        if (e.key === 'ArrowRight') {
            e.preventDefault();
            measure();
            const next = Math.min(1, ratioRef.current + 0.1);
            if (next >= 1) void confirm();
            else applyRatio(next);
            return;
        }
        if (e.key === 'ArrowLeft') {
            e.preventDefault();
            measure();
            applyRatio(Math.max(0, ratioRef.current - 0.1));
            return;
        }
        if (e.key === 'End' || e.key === 'Enter') {
            e.preventDefault();
            measure();
            void confirm();
        }
    };

    const travelPx = Math.round(ratio * travel);
    const settleClass = dragging ? 'transition-none' : SETTLE_CLASS;

    return (
        <div
            ref={trackRef}
            data-slot="slide-confirm"
            data-dragging={dragging ? 'true' : 'false'}
            data-confirmed={confirmed ? 'true' : 'false'}
            aria-disabled={disabled ? true : undefined}
            className={join(
                'relative h-12 overflow-hidden rounded-full bg-surface-region select-none touch-pan-y shadow-[inset_0_0_0_1px_var(--hairline)]',
                disabled && 'opacity-50',
                className
            )}
        >
            <div
                aria-hidden="true"
                className={join('absolute inset-y-0 -left-16 w-[calc(100%+4rem)] rounded-full bg-destructive', settleClass)}
                style={{
                    transform: confirmed
                        ? 'translate3d(0,0,0)'
                        : `translate3d(${Math.round(ratio * travel - travel - 4)}px,0,0)`,
                    opacity: confirmed ? 1 : Math.min(1, ratio * 5.5),
                }}
            />
            <span
                className="pointer-events-none absolute inset-0 flex items-center justify-center pl-10 text-sm font-medium text-muted-foreground"
                style={{ opacity: Math.max(0, 1 - ratio * 1.8) }}
            >
                {label}
            </span>
            <span
                aria-hidden={confirmed ? undefined : true}
                className={join(
                    'pointer-events-none absolute inset-0 flex items-center justify-center gap-1 text-sm font-semibold text-destructive-foreground',
                    confirmed ? 'opacity-100' : 'opacity-0'
                )}
                style={{
                    transform: confirmed ? 'none' : 'scale(0.96)',
                    transition: 'opacity 200ms var(--motion-enter-ease) 80ms, transform 280ms var(--motion-pop-ease) 80ms',
                }}
            >
                <Check className="size-4" />
                {confirmedLabel ?? label}
            </span>
            <div
                ref={thumbRef}
                role="slider"
                tabIndex={disabled ? -1 : 0}
                aria-label={label}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={Math.round(ratio * 100)}
                aria-disabled={disabled ? true : undefined}
                onPointerDown={onPointerDown}
                onPointerMove={onPointerMove}
                onPointerUp={onPointerUp}
                onPointerCancel={onPointerUp}
                onKeyDown={onKeyDown}
                className={join(
                    'absolute left-1 top-1 grid size-10 place-items-center rounded-full bg-raised text-destructive shadow-raised touch-none outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50',
                    disabled ? 'cursor-not-allowed' : dragging ? 'cursor-grabbing' : 'cursor-grab',
                    settleClass,
                    confirmed && 'opacity-0'
                )}
                style={{ transform: `translate3d(${travelPx}px,0,0)` }}
            >
                <ChevronsRight className="size-4" />
            </div>
        </div>
    );
}
