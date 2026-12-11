// No '@/' imports (G3). Hook-free: the digits are painted by globals.css pseudo-elements,
// so the only text node in the whole tree is the sr-only copy of the full value.
import type { CSSProperties, ReactElement } from 'react';

const join = (...v: Array<string | false | null | undefined>) => v.filter(Boolean).join(' ');

export function NumberTicker({ value, className }: { value: string | number; className?: string }): ReactElement {
    const text = String(value);
    const chars = Array.from(text);
    return (
        <span data-slot="number-ticker" className={join('relative inline-flex tabular-nums', className)}>
            <span className="sr-only">{text}</span>
            <span aria-hidden="true" data-ticker-mask="" className="inline-flex flex-wrap">
                {chars.map((ch, i) => {
                    // 从右往左的位序作 key：位数增减不会让低位数字重挂载、重跑滚入动画。
                    const pos = chars.length - i;
                    if (!/\d/.test(ch)) return <span key={`c${pos}`} data-ticker-char={ch} />;
                    return (
                        <span key={`d${pos}`} data-ticker-digit={ch}>
                            <span
                                data-ticker-strip=""
                                className="motion-reduce:animate-none motion-reduce:transition-none"
                                style={{ transform: `translateY(-${Number(ch) * 10}%)`, '--k': i } as CSSProperties}
                            />
                        </span>
                    );
                })}
            </span>
        </span>
    );
}
