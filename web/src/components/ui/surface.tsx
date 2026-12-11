// No '@/' imports (G3). Hook-free (G8). D3: Region 用静态 token 铺底，发丝描边由
// globals 里不分层的 [data-slot="region"] 规则提供，所以类名里不写 border/shadow。
import type { ComponentProps, ReactNode } from 'react';

export const SURFACE_CLASS = 'min-w-0 rounded-3xl border border-border bg-card p-4 sm:p-6';
export const REGION_CLASS = 'min-w-0 rounded-2xl bg-surface-region p-4';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

export function Surface({ className, children, ...props }: ComponentProps<'section'> & { children?: ReactNode }) {
    return (
        <section data-slot="surface" className={join(SURFACE_CLASS, className)} {...props}>
            {children}
        </section>
    );
}

export function Region({ className, children, ...props }: ComponentProps<'div'> & { children?: ReactNode }) {
    return (
        <div data-slot="region" className={join(REGION_CLASS, className)} {...props}>
            {children}
        </div>
    );
}
