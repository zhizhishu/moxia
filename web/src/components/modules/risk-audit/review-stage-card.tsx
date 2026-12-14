'use client';

import { useState } from 'react';
import { Seg, btn } from '@/components/modules/user/components/ui-bits';
import type { AuditStageMode, DecisionTriggerMode, OpenAIGrayZone } from '@/api/endpoints/request-audit-contract';
import { Card, CardBody, Field, inputCls } from './risk-fields';
import type { useRiskAuditPage } from './use-risk-audit-page';

type Page = ReturnType<typeof useRiskAuditPage>;

export function validGray(low: number, high: number) {
    return low >= 0 && low < high && high <= 1;
}

function GrayZone({ state, gray }: { state: Page; gray: OpenAIGrayZone }) {
    const { t } = state;
    const [low, setLow] = useState(String(gray.low));
    const [high, setHigh] = useState(String(gray.high));
    const valid = low !== '' && high !== '' && validGray(Number(low), Number(high));
    return (
        <>
            <div className="flex min-w-0 flex-wrap items-end gap-2">
                {(['low', 'high'] as const).map((key) => (
                    <div key={key} className="min-w-24 flex-1">
                        <Field label={t('stage.' + key)}>
                            <input type="number" min={0} max={1} step={0.01} className={inputCls} aria-label={t('stage.' + key)}
                                value={key === 'low' ? low : high}
                                onChange={(event) => (key === 'low' ? setLow : setHigh)(event.target.value)} />
                        </Field>
                    </div>
                ))}
                <button type="button" className={btn} disabled={!valid || state.setSetting.isPending}
                    onClick={() => state.mutateOpenAI({ gray: { low: Number(low), high: Number(high) } })}>
                    {t('stage.saveGray')}
                </button>
            </div>
            {!valid && <p role="alert" className="text-xs text-destructive">{t('stage.badGray')}</p>}
        </>
    );
}

export function ReviewStageCard({ state }: { state: Page }) {
    const { t, draft, saveScope, setOpenAIMode } = state;
    const modes: Record<'local' | 'openai' | 'decision', AuditStageMode> = {
        local: draft.local?.mode ?? 'block',
        openai: draft.openai ? draft.openai.mode ?? 'block' : 'off',
        decision: draft.decision?.mode ?? 'block',
    };
    const trigger = draft.decision?.trigger ?? 'always';
    const gray = draft.openai?.gray ?? { low: 0.3, high: 0.75 };
    const unchecked = draft.rules.filter((rule) => rule.enabled && rule.instructions.trim() && !rule.always_review);
    return (
        <Card title={t('stage.title')}>
            <CardBody>
                <div className="grid min-w-0 grid-cols-4 gap-4 md:grid-cols-8 lg:grid-cols-12">
                    {(['local', 'openai', 'decision'] as const).map((stage) => (
                        <div key={stage} className="col-span-4 min-w-0">
                            <Field label={t('stage.' + stage)}>
                                <Seg<AuditStageMode>
                                    glide className="w-full" itemClassName="min-w-0 px-0 text-xs"
                                    value={modes[stage]}
                                    onChange={(mode) => {
                                        if (stage === 'openai') setOpenAIMode(mode);
                                        else saveScope({ ...draft, [stage]: { ...draft[stage], mode } });
                                    }}
                                    options={(['off', 'observe', 'block'] as const).map((value) => ({ value, label: t('stage.' + value) }))}
                                />
                            </Field>
                        </div>
                    ))}
                </div>
                {modes.decision !== 'off' && (
                    <div className="mt-4 space-y-2">
                        <Seg<DecisionTriggerMode>
                            glide value={trigger} className="w-full max-w-full md:w-auto"
                            onChange={(next) => saveScope({ ...draft, decision: { ...draft.decision, trigger: next } })}
                            options={(['escalate', 'always'] as const).map((value) => ({ value, label: t('stage.' + value) }))}
                        />
                        {trigger === 'escalate' && <>
                            {modes.openai !== 'off' && <GrayZone key={gray.low + ':' + gray.high} state={state} gray={gray} />}
                            {unchecked.length > 0 && <p role="status" className="break-words text-xs text-muted-foreground">
                                {t('stage.warning', { names: unchecked.map((rule) => rule.name || rule.id).join('、') })}
                            </p>}
                        </>}
                    </div>
                )}
            </CardBody>
        </Card>
    );
}
