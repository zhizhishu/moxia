// No '@/' imports (G3). Hook-free (G8). The owner row/card carries `group/row`.
import type { ComponentProps } from 'react';

export const INTENT_ROW = 'group/row';
export const INTENT_ACTIONS_CLASS =
    'flex shrink-0 items-center gap-1 transition-[opacity,translate] duration-160 ease-soft motion-reduce:transition-opacity ' +
    'md:pointer-events-none md:translate-x-1.5 md:opacity-0 ' +
    'md:group-hover/row:pointer-events-auto md:group-hover/row:translate-x-0 md:group-hover/row:opacity-100 ' +
    'md:group-focus-within/row:pointer-events-auto md:group-focus-within/row:translate-x-0 md:group-focus-within/row:opacity-100 ' +
    'pointer-coarse:pointer-events-auto pointer-coarse:translate-x-0 pointer-coarse:opacity-100';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

export function IntentActions({ pinned = false, className, ...props }: ComponentProps<'div'> & { pinned?: boolean }) {
    return (
        <div
            data-slot="intent-actions"
            className={join(pinned ? 'flex shrink-0 items-center gap-1' : INTENT_ACTIONS_CLASS, className)}
            {...props}
        />
    );
}
