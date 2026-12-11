// No '@/' imports (G3). Hook-free: bar heights come from props, growth is CSS-only.
import type { CSSProperties, ReactElement } from 'react';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

export function MicroBars({ values, className, label }: { values: number[]; className?: string; label?: string }): ReactElement {
    const safe = values.map((v) => (Number.isFinite(v) && v > 0 ? v : 0));
    const max = Math.max(0, ...safe);
    return (
        <div
            data-slot="micro-bars"
            role={label ? 'img' : undefined}
            aria-label={label}
            aria-hidden={label ? undefined : true}
            className={join('flex h-4 items-end gap-1', className)}
        >
            {safe.map((v, i) => (
                <i
                    key={i}
                    className={join('block w-1 rounded-full motion-reduce:animate-none', i === safe.length - 1 ? 'bg-primary' : 'bg-primary/28')}
                    style={{ height: `max(2px, ${(max > 0 ? (v / max) * 100 : 0).toFixed(1)}%)`, '--i': i } as CSSProperties}
                />
            ))}
        </div>
    );
}
