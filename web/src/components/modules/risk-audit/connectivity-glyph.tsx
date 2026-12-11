import { Activity, CircleCheck, CircleX, Loader2 } from 'lucide-react';
import { cn } from '@/lib/utils';

export type ConnectivityState = 'idle' | 'testing' | 'passed' | 'failed';

/** 一次性连通测试的四态：测试中 > 有结果（通过/失败）> 空闲。 */
export function connectivityState(view: { testing: boolean; result?: { ok: boolean } | null }): ConnectivityState {
    if (view.testing) return 'testing';
    if (view.result) return view.result.ok ? 'passed' : 'failed';
    return 'idle';
}

const LAYER = 'size-4 [grid-area:1/1] transition-[opacity,scale,filter] duration-[180ms] ease-out motion-reduce:transition-opacity';
const OFF = 'scale-75 opacity-0 blur-[2px] motion-reduce:scale-100 motion-reduce:blur-none';
const ON = 'scale-100 opacity-100 blur-none duration-[240ms] ease-pop';

/** 四层叠放、零文本的状态图标（inline-grid 同格叠放，宽度恒定 16px，不让按钮跳宽）。 */
export function ConnectivityGlyph({ state }: { state: ConnectivityState }) {
    return (
        <span aria-hidden="true" data-slot="connectivity-glyph" className="inline-grid size-4 shrink-0 place-items-center">
            <Activity className={cn(LAYER, state === 'idle' ? ON : OFF)} />
            <Loader2 className={cn(LAYER, state === 'testing' ? cn(ON, 'animate-spin motion-reduce:animate-pulse') : OFF)} />
            <CircleCheck className={cn(LAYER, state === 'passed' ? cn(ON, 'duration-[360ms]') : OFF)} />
            <CircleX className={cn(LAYER, state === 'failed' ? ON : OFF)} />
        </span>
    );
}
