'use client';

/** 七个检测器的开关组：组内至少留一个，空串（= 全部检测器）绝不由“逐个取消”得到。 */

import { useState } from 'react';
import { cn } from '@/lib/utils';
import { DETECTORS, normalizeFlags, resolveFlags } from './flags';

/** 拦下“取消最后一个”时的说明：按作用域讲真话——渠道空串是“继承全局”，不是“全部检测器”。 */
const KEEP_ONE_HINT: Record<'global' | 'channel', string> = {
    global: '至少保留一个检测器：全局默认清空等于全部七个检测器。要停止脱敏，请关闭上方的总开关。',
    channel: '至少保留一个检测器：这个渠道清空会退回「继承全局默认」（全局默认再空才是全部检测器）。要停止该渠道的脱敏，请在「脱敏范围」里排除这个渠道。',
};

export type DetectorPickerProps = {
    /** 实际生效的检测器串；空串按后端语义 = 全部七个。 */
    flags: string;
    /** global = 全局默认列表（停用走总开关）；channel = 单渠道（停用走上方「脱敏范围」里对这个渠道的排除）。 */
    scope: 'global' | 'channel';
    /** 继承全局默认时用虚线边框区分。 */
    inherited?: boolean;
    disabled?: boolean;
    onChange: (next: string) => void;
};

export function DetectorPicker({ flags, scope, inherited = false, disabled = false, onChange }: DetectorPickerProps) {
    const [blocked, setBlocked] = useState(false);
    const effective = resolveFlags(flags);

    const toggle = (letter: string) => {
        const active = effective.includes(letter);
        const next = active
            ? normalizeFlags(effective.split('').filter((c) => c !== letter).join(''))
            : normalizeFlags(effective + letter);
        // 空串在后端等于「全部检测器」：逐个取消到空 = 偷偷全开，这里直接拦下。
        if (next === '') {
            setBlocked(true);
            return;
        }
        setBlocked(false);
        onChange(next);
    };

    return (
        <>
            {/* 七个检测器是独立多选开关，不是单选分段：保持一排可反复点按的芯片。 */}
            <div className="flex flex-wrap gap-2">
                {DETECTORS.map((detector) => {
                    const active = effective.includes(detector.letter);
                    return (
                        <button
                            key={detector.letter}
                            type="button"
                            data-compact="true"
                            title={`${detector.name} — ${detector.hint}`}
                            aria-pressed={active}
                            disabled={disabled}
                            onClick={() => toggle(detector.letter)}
                            className={cn(
                                'inline-flex h-8 min-w-8 items-center justify-center rounded-lg border px-2 text-xs font-medium transition-colors disabled:opacity-50',
                                active
                                    ? 'border-primary/50 bg-primary/15 text-primary'
                                    : 'border-raised-border bg-raised text-muted-foreground shadow-raised hover:bg-muted hover:text-foreground',
                                inherited && active && 'border-dashed'
                            )}
                        >
                            {detector.letter}
                        </button>
                    );
                })}
            </div>
            {blocked && (
                <p role="alert" className="mt-2 text-xs leading-5 text-amber-600 dark:text-amber-400">
                    {KEEP_ONE_HINT[scope]}
                </p>
            )}
        </>
    );
}
