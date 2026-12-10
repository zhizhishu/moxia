'use client';

import { useTranslations } from 'next-intl';
import type { RequestStatus } from './history-panels';

export interface StageReplay {
    playing: boolean;
    current: number;
    total: number;
    speed: number;
    clock: string;
    marks: RequestStatus[];
    onJump: (index: number) => void;
    onSpeed: (speed: number) => void;
    onStop: () => void;
}

const REPLAY_SPEEDS = [1, 2, 4, 8];

function cx(...parts: Array<string | false | null | undefined>): string {
    return parts.filter(Boolean).join(' ');
}

/** 回放条：时钟、进度点与倍速/停止，沿用 .rp-* 既有样式钩子。 */
export function StageReplayBar({ replay }: { replay: StageReplay }) {
    const t = useTranslations('liveRouting');
    return (
        <div className="rt-replay" role="group" aria-label={t('replayTag')}>
            <div className="rp-top">
                <span className="rp-tag">{t('replayTag')}</span>
                <span className="rp-clock">{replay.clock}</span>
                <span className="rp-count">
                    {t('replayProgress', { current: Math.min(replay.current + 1, replay.total), total: replay.total })}
                </span>
                {replay.speed > 1 ? <span className="rp-count">{t('replaySkipping', { factor: replay.speed })}</span> : null}
                <div className="rp-speeds">
                    {REPLAY_SPEEDS.map((speed) => (
                        <button
                            key={speed}
                            type="button"
                            data-compact="true"
                            className={cx('rp-speed', speed === replay.speed && 'on')}
                            aria-pressed={speed === replay.speed}
                            aria-label={t('replaySpeed', { speed })}
                            onClick={() => replay.onSpeed(speed)}
                        >
                            {speed}×
                        </button>
                    ))}
                </div>
                <button type="button" data-compact="true" className="rp-stop" onClick={replay.onStop}>
                    {t('replayStop')}
                </button>
            </div>
            <ol className="rp-track">
                {replay.marks.map((status, index) => (
                    <li key={index}>
                        <button
                            type="button"
                            data-compact="true"
                            className={cx('rp-mark', `is-${status}`, index === replay.current && 'on')}
                            aria-current={index === replay.current ? 'step' : undefined}
                            aria-label={t('replayProgress', { current: index + 1, total: replay.total })}
                            onClick={() => replay.onJump(index)}
                        />
                    </li>
                ))}
            </ol>
        </div>
    );
}
