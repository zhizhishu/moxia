'use client';

import { useState } from 'react';
import { Seg, btn } from '@/components/modules/user/components/ui-bits';
import type { AuditStageMode, DecisionTriggerMode, OpenAIGrayZone } from '@/api/endpoints/request-audit-contract';
import { Field, inputCls } from './risk-fields';
import type { useRiskAuditPage } from './use-risk-audit-page';

type Page = ReturnType<typeof useRiskAuditPage>;

export function validGray(low: number, high: number) {
    return low >= 0 && low < high && high <= 1;
}

function GrayZone({ state, gray }: { state: Page; gray: OpenAIGrayZone }) {
    const { t } = state;
    const [low, setLow] = useState(String(gray.low));
    const [high, setHigh] = useState(String(gray.high));
    const valid = low.trim() !== '' && high.trim() !== '' && validGray(Number(low), Number(high));
    return (
        <>
            <div className="grid min-w-0 grid-cols-2 items-end gap-2 md:flex md:flex-wrap">
                {(['low', 'high'] as const).map((key) => (
                    <div key={key} className="min-w-0 md:flex-1">
                        <Field label={t('stage.' + key)}>
                            <input type="number" min={0} max={1} step={0.01} className={inputCls + ' min-w-0 max-sm:min-h-11 max-sm:text-base'} aria-label={t('stage.' + key)}
                                value={key === 'low' ? low : high}
                                onChange={(event) => (key === 'low' ? setLow : setHigh)(event.target.value)} />
                        </Field>
                    </div>
                ))}
                <button type="button" className={btn + ' col-span-2 min-w-0 max-sm:min-h-11'} disabled={!valid || state.setSetting.isPending}
                    onClick={() => {
                        if (valid && !state.setSetting.isPending) state.mutateOpenAI({ gray: { low: Number(low), high: Number(high) } });
                    }}>
                    {t('stage.saveGray')}
                </button>
            </div>
            {!valid && <p role="alert" className="text-xs text-destructive">{t('stage.badGray')}</p>}
        </>
    );
}

type Stage = 'local' | 'openai' | 'decision';

export function StageModeSeg({ state, stage }: { state: Page; stage: Stage }) {
    const { t, draft, saveScope, setOpenAIMode } = state;
    const value = draft[stage]?.mode ?? (stage === 'openai' && !draft.openai ? 'off' : 'block');
    return (
        <div role="group" aria-label={t('stage.' + stage)} className="min-w-0 max-w-full basis-full md:basis-auto">
            <Seg<AuditStageMode>
                glide className="w-full md:w-auto" itemClassName="min-w-0 whitespace-normal px-0 text-xs md:px-2"
                value={value}
                onChange={(mode) => {
                    if (stage === 'openai') setOpenAIMode(mode);
                    else saveScope({ ...draft, [stage]: { ...draft[stage], mode } });
                }}
                options={(['off', 'observe', 'block'] as const).map((value) => ({ value, label: t('stage.' + value) }))}
            />
        </div>
    );
}

export function DecisionTriggerControls({ state }: { state: Page }) {
    const { t, draft, saveScope } = state;
    if (draft.decision?.mode === 'off') return null;
    const trigger = draft.decision?.trigger ?? 'always';
    const gray = draft.openai?.gray ?? { low: 0.3, high: 0.75 };
    const unchecked = draft.rules.filter((rule) => rule.enabled && rule.instructions.trim() && !rule.always_review);
    return (
        <div className="mb-4 min-w-0 space-y-2">
            <Seg<DecisionTriggerMode>
                glide value={trigger} className="w-full max-w-full md:w-auto"
                itemClassName="min-w-0 whitespace-normal px-0 text-xs md:px-2"
                onChange={(next) => saveScope({ ...draft, decision: { ...draft.decision, trigger: next } })}
                options={(['escalate', 'always'] as const).map((value) => ({ value, label: t('stage.' + value) }))}
            />
            {trigger === 'escalate' && <>
                {draft.openai && draft.openai.mode !== 'off' && (
                    <GrayZone key={gray.low + ':' + gray.high} state={state} gray={gray} />
                )}
                {unchecked.length > 0 && <p role="status" className="break-words text-xs text-muted-foreground">
                    {t('stage.warning', { names: unchecked.map((rule) => rule.name || rule.id).join('、') })}
                </p>}
            </>}
        </div>
    );
}
