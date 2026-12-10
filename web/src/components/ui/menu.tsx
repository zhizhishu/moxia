'use client';

import {
    cloneElement,
    createContext,
    isValidElement,
    useContext,
    useEffect,
    useRef,
    useState,
    type ComponentProps,
    type CSSProperties,
    type KeyboardEvent,
    type ReactElement,
    type ReactNode,
    type Ref,
    type RefCallback,
} from 'react';
import {
    FloatingFocusManager,
    FloatingPortal,
    autoUpdate,
    flip,
    offset,
    shift,
    useClick,
    useDismiss,
    useFloating,
    useInteractions,
    useRole,
    type FloatingContext,
} from '@floating-ui/react';
import { Check, ChevronRight } from 'lucide-react';
import { useSafeSubmenu } from '../../hooks/use-safe-submenu';
import type { Side } from '../../lib/safe-triangle';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

/** Assign a node to every ref attached to one element (floating-ui reference setter + the child's own ref). */
function mergeRefs<T>(refs: Array<Ref<T> | undefined>): RefCallback<T> {
    return (node) => {
        for (const ref of refs) {
            if (!ref) continue;
            if (typeof ref === 'function') ref(node);
            else (ref as { current: T | null }).current = node;
        }
    };
}

const PANEL_CLASS =
    'z-[var(--z-overlay)] min-w-48 overflow-y-auto overscroll-contain rounded-xl border border-border bg-popover p-1 text-popover-foreground shadow-lg outline-none ' +
    'transition-[opacity,scale,translate] duration-220 ease-enter data-[state=closed]:duration-150 data-[state=closed]:ease-exit motion-reduce:transition-opacity';
const ITEM_CLASS =
    'flex w-full items-center gap-2 rounded-lg px-2 py-2 text-left text-sm text-foreground outline-none data-[active=true]:bg-foreground/5 focus-visible:-outline-offset-2 disabled:opacity-50';

type MenuCtxValue = {
    open: boolean;
    setOpen: (v: boolean) => void;
    context: FloatingContext;
    setReference: (el: HTMLElement | null) => void;
    setFloating: (el: HTMLElement | null) => void;
    referenceProps: ReturnType<typeof useInteractions>['getReferenceProps'];
    floatingProps: ReturnType<typeof useInteractions>['getFloatingProps'];
    floatingStyles: CSSProperties;
    sub: ReturnType<typeof useSafeSubmenu>;
    coarse: boolean;
};
const MenuCtx = createContext<MenuCtxValue | null>(null);

const IndexCtx = createContext<{ next: () => number } | null>(null);

function useMenuCtx(): MenuCtxValue {
    const ctx = useContext(MenuCtx);
    if (!ctx) throw new Error('Menu components must be used inside <Menu>');
    return ctx;
}

/** Stable per-render slot index used only to identify a submenu trigger in the hover state machine. */
function useMenuIndex(): number {
    const counter = useContext(IndexCtx);
    const slot = useRef(-1);
    if (counter && slot.current < 0) slot.current = counter.next();
    return slot.current;
}

function useCoarsePointer(): boolean {
    const [coarse, setCoarse] = useState(false);
    useEffect(() => {
        const hover = window.matchMedia('(hover: none), (pointer: coarse)');
        const width = window.matchMedia('(max-width: 767px)');
        const sync = () => setCoarse(hover.matches || width.matches);
        sync();
        hover.addEventListener('change', sync);
        width.addEventListener('change', sync);
        return () => {
            hover.removeEventListener('change', sync);
            width.removeEventListener('change', sync);
        };
    }, []);
    return coarse;
}

export function Menu({
    children,
    open: controlledOpen,
    onOpenChange,
}: {
    children: ReactNode;
    open?: boolean;
    onOpenChange?: (open: boolean) => void;
}) {
    const [uncontrolled, setUncontrolled] = useState(false);
    const open = controlledOpen ?? uncontrolled;
    const setOpen = (v: boolean) => {
        if (controlledOpen === undefined) setUncontrolled(v);
        onOpenChange?.(v);
    };
    const sub = useSafeSubmenu();
    const coarse = useCoarsePointer();
    const { refs, floatingStyles, context } = useFloating({
        open,
        onOpenChange: setOpen,
        placement: 'bottom-start',
        middleware: [offset(4), flip({ padding: 8 }), shift({ padding: 8 })],
        whileElementsMounted: autoUpdate,
    });
    const { getReferenceProps, getFloatingProps } = useInteractions([
        useClick(context),
        useDismiss(context),
        useRole(context, { role: 'menu' }),
    ]);
    return (
        <MenuCtx.Provider
            value={{
                open,
                setOpen,
                context,
                setReference: refs.setReference,
                setFloating: refs.setFloating,
                referenceProps: getReferenceProps,
                floatingProps: getFloatingProps,
                floatingStyles,
                sub,
                coarse,
            }}
        >
            {children}
        </MenuCtx.Provider>
    );
}

export function MenuTrigger({
    asChild = false,
    children,
    ...buttonProps
}: Omit<ComponentProps<'button'>, 'children'> & { asChild?: boolean; children: ReactNode }) {
    const { setReference, referenceProps, open } = useMenuCtx();
    if (asChild && isValidElement(children)) {
        const child = children as ReactElement<ComponentProps<'button'>>;
        // The reference element must be the child itself: a `display: contents` wrapper has no box, so
        // floating-ui would measure 0x0 and anchor the panel at the viewport origin.
        const { ref: childRef, ...childProps } = child.props;
        const { ref: ownRef, ...triggerProps } = buttonProps;
        // getReferenceProps returns Record<string, unknown>; narrow it back onto the trigger props.
        const mergedProps = referenceProps({ ...childProps, ...triggerProps }) as Partial<ComponentProps<'button'>>;
        return cloneElement(child, {
            ...mergedProps,
            ref: mergeRefs<HTMLButtonElement>([setReference, childRef, ownRef]),
            'aria-expanded': open,
        });
    }
    return (
        <button type="button" {...buttonProps} {...referenceProps()} ref={setReference}>
            {children}
        </button>
    );
}

function focusSibling(current: HTMLElement, dir: 1 | -1, root: HTMLElement) {
    const items = Array.from(root.querySelectorAll<HTMLElement>('[role^="menuitem"]:not([disabled])'));
    const at = items.indexOf(current);
    if (at < 0) return;
    items[(at + dir + items.length) % items.length]?.focus();
}

export function MenuContent({
    align = 'start',
    className,
    children,
}: {
    align?: 'start' | 'end';
    className?: string;
    children: ReactNode;
}) {
    const { open, context, setFloating, floatingProps, floatingStyles, sub } = useMenuCtx();
    if (!open) return null;
    return (
        <FloatingPortal>
            <FloatingFocusManager context={context} modal={false} initialFocus={-1}>
                <div
                    ref={setFloating}
                    role="menu"
                    data-slot="menu-content"
                    data-morphing-dialog-ignore-outside
                    data-state={open ? 'open' : 'closed'}
                    className={join(PANEL_CLASS, align === 'end' ? 'origin-top-right' : 'origin-top-left', className)}
                    style={floatingStyles}
                    {...floatingProps({
                        ...sub.rootProps,
                        onKeyDown: (e: KeyboardEvent<Element>) => {
                            const target = e.target;
                            if (!(target instanceof HTMLElement)) return;
                            if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                                e.preventDefault();
                                focusSibling(target, e.key === 'ArrowDown' ? 1 : -1, e.currentTarget as HTMLElement);
                            }
                        },
                    })}
                >
                    <IndexCtx.Provider
                        value={{
                            next: (() => {
                                let next = -1;
                                return () => {
                                    next += 1;
                                    return next;
                                };
                            })(),
                        }}
                    >
                        {children}
                    </IndexCtx.Provider>
                </div>
            </FloatingFocusManager>
        </FloatingPortal>
    );
}

export function MenuItem({
    icon,
    onSelect,
    destructive = false,
    checked,
    disabled = false,
    className,
    children,
    ...props
}: Omit<ComponentProps<'button'>, 'onSelect' | 'checked'> & {
    icon?: ReactNode;
    onSelect?: () => void;
    destructive?: boolean;
    checked?: boolean;
}) {
    const { setOpen } = useMenuCtx();
    const radio = checked !== undefined;
    return (
        <button
            type="button"
            role={radio ? 'menuitemradio' : 'menuitem'}
            aria-checked={radio ? checked : undefined}
            aria-disabled={disabled || undefined}
            disabled={disabled}
            data-active={false}
            className={join(ITEM_CLASS, destructive && 'text-destructive', className)}
            onClick={() => {
                if (disabled) return;
                onSelect?.();
                setOpen(false);
            }}
            {...props}
        >
            {icon ? <span className="flex size-4 shrink-0 items-center justify-center text-muted-foreground">{icon}</span> : null}
            <span className="min-w-0 flex-1 truncate">{children}</span>
            {radio && checked ? <Check className="size-4 shrink-0 text-muted-foreground" /> : null}
        </button>
    );
}

export function MenuSeparator() {
    return <div role="separator" className="my-1 h-px bg-border" />;
}

export function SubMenu({
    icon,
    label,
    disabled = false,
    children,
}: {
    icon?: ReactNode;
    label: ReactNode;
    disabled?: boolean;
    children: ReactNode;
}) {
    const { sub, coarse } = useMenuCtx();
    const index = useMenuIndex();
    const [inlineOpen, setInlineOpen] = useState(false);
    const triggerRef = useRef<HTMLButtonElement | null>(null);
    const [side, setSide] = useState<Side>('right');
    const { refs, floatingStyles, context, placement } = useFloating({
        open: !coarse && sub.openIndex === index,
        onOpenChange: () => {},
        placement: 'right-start',
        middleware: [
            offset({ mainAxis: 4, crossAxis: -4 }),
            flip({ fallbackPlacements: ['left-start'], padding: 8 }),
            shift({ padding: 8 }),
        ],
        whileElementsMounted: autoUpdate,
    });
    useEffect(() => {
        setSide(placement.startsWith('left') ? 'left' : 'right');
    }, [placement]);
    useEffect(() => {
        sub.setSide(side);
    }, [side, sub]);
    const trigger = (
        <button
            ref={mergeRefs<HTMLButtonElement>([triggerRef, refs.setReference])}
            type="button"
            role="menuitem"
            aria-haspopup="menu"
            aria-expanded={coarse ? inlineOpen : sub.openIndex === index}
            aria-disabled={disabled || undefined}
            disabled={disabled}
            data-active={false}
            className={ITEM_CLASS}
            {...sub.itemProps(index, true)}
            onClick={(e) => {
                sub.itemProps(index, true).onClick();
                if (coarse) {
                    e.preventDefault();
                    setInlineOpen((v) => !v);
                }
            }}
        >
            {icon ? <span className="flex size-4 shrink-0 items-center justify-center text-muted-foreground">{icon}</span> : null}
            <span className="min-w-0 flex-1 truncate">{label}</span>
            <ChevronRight className={join('size-4 shrink-0 text-muted-foreground transition-transform duration-200', inlineOpen && coarse && 'rotate-90')} />
        </button>
    );

    if (coarse) {
        return (
            <div>
                {trigger}
                {inlineOpen ? (
                    <div role="menu" data-slot="menu-content" className={join(PANEL_CLASS, 'relative mt-1 border-0 pl-6 shadow-none')}>
                        {children}
                    </div>
                ) : null}
            </div>
        );
    }

    return (
        <div>
            {trigger}
            {sub.openIndex === index ? (
                <FloatingPortal>
                    <FloatingFocusManager context={context} modal={false} initialFocus={-1}>
                        <div
                            ref={(el) => {
                                refs.setFloating(el);
                                sub.registerPanel(el);
                            }}
                            role="menu"
                            data-slot="menu-content"
                            data-morphing-dialog-ignore-outside
                            data-state="open"
                            className={join(PANEL_CLASS, side === 'left' ? 'origin-top-right' : 'origin-top-left')}
                            style={floatingStyles}
                            {...sub.panelProps}
                            onKeyDown={(e: KeyboardEvent<HTMLElement>) => {
                                if (e.key === 'ArrowLeft' || e.key === 'Escape') {
                                    e.preventDefault();
                                    e.stopPropagation();
                                    sub.close();
                                    triggerRef.current?.focus();
                                    return;
                                }
                                const target = e.target;
                                if (!(target instanceof HTMLElement)) return;
                                if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                                    e.preventDefault();
                                    focusSibling(target, e.key === 'ArrowDown' ? 1 : -1, e.currentTarget);
                                }
                            }}
                        >
                            {children}
                        </div>
                    </FloatingFocusManager>
                </FloatingPortal>
            ) : null}
        </div>
    );
}
