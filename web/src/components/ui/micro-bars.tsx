// No '@/' imports (G3). Hook-free: bar heights come from props, growth is CSS-only.
import type { CSSProperties, ReactElement } from 'react';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

type MicroBarsProps = {
    values: number[];
    className?: string;
    label?: string;
    failedValues?: number[];
    titles?: string[];
};

export function MicroBars({ values, className, label }: { values: number[]; className?: string; label?: string }): ReactElement;
export function MicroBars(props: MicroBarsProps): ReactElement;
export function MicroBars({ values, className, label, failedValues, titles }: MicroBarsProps): ReactElement {
    const safe = values.map((v) => (Number.isFinite(v) && v > 0 ? v : 0));
    const max = Math.max(0, ...safe);
    return (
        <div
            data-slot="micro-bars"
            role={label ? 'img' : undefined}
            aria-label={label}
            aria-hidden={label ? undefined : true}
            className={join('flex items-end gap-1', failedValues ? 'h-16' : 'h-4', className)}
        >
            {safe.map((v, i) => {
                const failed = failedValues?.[i] ?? 0;
                const share = v > 0 ? Math.min(1, failed / v) : 0;
                return <i
                    key={i}
                    title={titles?.[i]}
                    className={join(
                        'relative block overflow-hidden motion-reduce:animate-none',
                        failedValues ? 'min-w-0 flex-1 rounded-sm' : 'w-1 rounded-full',
                        failedValues && !v ? 'bg-muted' : i === safe.length - 1 ? 'bg-primary' : 'bg-primary/28',
                    )}
                    style={{ height: `max(2px, ${(max > 0 ? (v / max) * 100 : 0).toFixed(1)}%)`, '--i': i } as CSSProperties}
                >
                    {share > 0 && <span className="absolute inset-x-0 bottom-0 bg-destructive" style={{ height: `${share * 100}%` }} />}
                </i>;
            })}
        </div>
    );
}
