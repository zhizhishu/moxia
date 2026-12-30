import { useLayoutEffect, useRef } from 'react';
import { measurePetEnvironment } from './position';

// The launcher never moves between pages. Only the chat history scrolls; the
// keyboard, dock and cutouts are outside the window's available rectangle.
export function useInkDock(route: string) {
    const ref = useRef<HTMLDivElement>(null);
    useLayoutEffect(() => {
        const root = ref.current;
        if (!root) return;
        const launcher = root.querySelector<HTMLElement>('[data-admin-pet]');
        let frame = 0;
        const moved = new Set<HTMLElement>();
        function reserve() {
            if (!launcher) return;
            const box = launcher.getBoundingClientRect();
            const near = new Set<HTMLElement>();
            if (window.innerWidth < 768 && box.width > 0) {
                // Hit-test the small strip instead of scanning a whole virtual list on scroll.
                for (const dx of [2, 25, 53]) for (const dy of [2, 22, 45]) {
                    const els = document.elementsFromPoint(box.left + dx, box.top + dy);
                    const el = els.find(n => n.matches('main [data-slot="switch"]'));
                    if (el instanceof HTMLElement) near.add(el);
                }
            }
            for (const el of moved) {
                const pos = el.getBoundingClientRect();
                if (innerWidth >= 768 || !pos.width || pos.bottom < box.top || pos.top > box.bottom || !el.isConnected) {
                    el.removeAttribute('data-dock-clearance'); moved.delete(el);
                }
            }
            for (const el of near) {
                el.setAttribute('data-dock-clearance', ''); moved.add(el);
            }
        }
        function schedule() {
            if (frame) return;
            frame = requestAnimationFrame(() => { frame = 0; reserve(); });
        }
        function measure() {
            if (!root) return;
            const { layout, visible, usable } = measurePetEnvironment(document, window);
            const phone = layout.width < 768;
            const tight = visible.height < 550;
            const gap = tight ? 4 : 8;
            const launcherHeight = phone ? 48 : 54;
            const extra = Math.max(0, Math.min(phone ? 6 : 16, (usable.width - 240) / 2));
            const room = Math.max(0, usable.height - launcherHeight - gap);
            root.style.right = `${Math.max(0, layout.width - usable.left - usable.width) + extra}px`;
            root.style.bottom = `${Math.max(0, layout.height - usable.top - usable.height) + (phone ? 0 : 8)}px`;
            root.style.setProperty('--ink-width', `${Math.max(0, Math.min(phone ? 350 : 414, usable.width - extra * 2))}px`);
            root.style.setProperty('--ink-height', `${Math.min(room, tight ? visible.height * .66 : visible.height * (phone ? .57 : .6), phone ? 515 : 550)}px`);
            root.style.setProperty('--ink-gap', `${gap}px`);
            root.toggleAttribute('data-compact', room < 260 || tight);
            schedule();
        }
        const observer = new ResizeObserver(measure);
        observer.observe(document.documentElement);
        const dock = document.querySelector('[data-mobile-dock]');
        if (dock) observer.observe(dock);
        const main = document.querySelector('main');
        // An entering page can still be transformed (or not hit-testable) on
        // the first frame. Recheck once after it settles, not on an interval.
        let settle = 0;
        function scheduleAfterLayout() {
            schedule();
            if (window.innerWidth >= 768 || settle) return;
            settle = window.setTimeout(() => { settle = 0; schedule(); }, 460);
        }
        const changes = new MutationObserver(scheduleAfterLayout);
        if (main) changes.observe(main, { childList: true, subtree: true });
        main?.addEventListener('animationend', schedule);
        window.addEventListener('scroll', schedule, { capture: true, passive: true });
        window.addEventListener('resize', measure);
        const vv = window.visualViewport;
        vv?.addEventListener('resize', measure);
        vv?.addEventListener('scroll', measure);
        measure();
        scheduleAfterLayout();
        return () => {
            main?.removeEventListener('animationend', schedule);
            if (settle) window.clearTimeout(settle);
            window.removeEventListener('scroll', schedule, true);
            window.removeEventListener('resize', measure);
            vv?.removeEventListener('resize', measure);
            vv?.removeEventListener('scroll', measure);
            observer.disconnect(); changes.disconnect();
            if (frame) cancelAnimationFrame(frame);
            for (const el of moved) el.removeAttribute('data-dock-clearance');
        };
    }, [route]);
    return ref;
}
