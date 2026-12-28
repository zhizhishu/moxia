'use client';

import { useEffect, useRef, useState, type CSSProperties } from 'react';
import { isMobileViewport, useIsMobile } from '@/hooks/useIsMobile';

/** Both the user form and its nested Key form must fit above the software keyboard. */
export function useMobileDialogStyle(open: boolean, inset: '0.5rem' | '1rem'): CSSProperties | undefined {
    const topInset = `max(${inset}, env(safe-area-inset-top, 0px))`;
    const bottomInset = `max(${inset}, env(safe-area-inset-bottom, 0px))`;
    const mobile = useIsMobile();
    const [bounds, setBounds] = useState<{ height: number; top: number } | null>(null);
    useEffect(() => {
        if (!open || !mobile) return;
        const viewport = window.visualViewport;
        if (!viewport) return;
        const sync = () => {
            const height = Math.round(viewport.height);
            const top = Math.max(0, Math.round(viewport.offsetTop));
            setBounds((last) => last && last.height === height && last.top === top ? last : { height, top });
        };
        sync();
        viewport.addEventListener('resize', sync);
        viewport.addEventListener('scroll', sync);
        window.addEventListener('resize', sync);
        return () => {
            viewport.removeEventListener('resize', sync);
            viewport.removeEventListener('scroll', sync);
            window.removeEventListener('resize', sync);
        };
    }, [open, mobile]);

    const height = `max(0px, calc(${bounds ? `${bounds.height}px` : '100dvh'} - ${topInset} - ${bottomInset}))`;
    return open && mobile ? {
        top: `calc(${bounds?.top ?? 0}px + ${topInset})`, bottom: 'auto', margin: 0,
        left: `max(${inset}, env(safe-area-inset-left, 0px))`, right: `max(${inset}, env(safe-area-inset-right, 0px))`,
        width: 'auto', maxWidth: 'none', height, maxHeight: height,
    } : undefined;
}

export function useKeyDialogFrame(open: boolean, creating: boolean) {
    const ref = useRef<HTMLDivElement>(null);
    const style = useMobileDialogStyle(open, '0.5rem');
    const onOpenAutoFocus = (event: Event) => {
        const target = isMobileViewport() ? '[data-slot="dialog-title"]' : creating ? '[data-key-name]' : null;
        const element = target && ref.current?.querySelector<HTMLElement>(target);
        if (element) {
            event.preventDefault();
            element.focus({ preventScroll: true });
        }
    };
    return { ref, style, onOpenAutoFocus };
}
