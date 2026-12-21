'use client';
import { useMemo, useState, type CSSProperties } from 'react';
import { useTranslations } from 'next-intl';
import { ChevronDown, Loader2, Sparkles } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Switch } from '@/components/ui/switch';
import { toast } from '@/components/common/Toast';
import { cn } from '@/lib/utils';
import type { Channel } from '@/api/endpoints/channel';
import { useCreateCreativeRound, type CreativeKind, type CreativeReasoningEffort } from '@/api/endpoints/model-audit';
import { getSelectedChannelModels } from '@/components/modules/channel/channel-utils';
import { MultiPicker, type MultiPickerOption } from './MultiPicker';
import { CREATIVE_EFFORT_OPTIONS, PELICAN_PROMPT } from './v6';
const MAX_MODELS = 12;
const PROMPT_LIMIT = 4000;
const PRESETS: { kind: CreativeKind; label: string; prompt: string }[] = [
    { kind: 'pelican', label: 'pelican', prompt: PELICAN_PROMPT },
    {
        kind: 'html',
        label: 'html',
        prompt: 'Create a single self-contained HTML page (inline CSS and JavaScript, no external files or network requests) that shows an animated pelican riding a bicycle. Reply with the complete HTML document in one code block.',
    },
    { kind: 'custom', label: 'custom', prompt: '' },
];

const SEP = '::';

function isChatChannel(channel: Channel): boolean {
    // 与 outbound.IsChatChannelType 一致：只收聊天协议，新专用渠道不会混入。
    return [0, 1, 2, 3, 6].includes(channel.type);
}

export function CreativeRoundComposer({ channels, hasHistory, budget, capable, onCreated, online }: {
    channels: Channel[]; hasHistory: boolean; budget?: {remaining: number; limit: number};
    capable: boolean; onCreated: (id: string) => void; online: boolean;
}) {
    const t = useTranslations('modelAudit.pelican');
    const [expanded, setExpanded] = useState(false);
    const [kind, setKind] = useState<CreativeKind>('pelican');
    const [reasoningEffort, setReasoningEffort] = useState<CreativeReasoningEffort>('high');
    const [customPrompt, setCustomPrompt] = useState('');
    const [targets, setTargets] = useState<string[]>([]);
    const [autoRetryInvalid, setAutoRetryInvalid] = useState(false);
    const createRound = useCreateCreativeRound();
    const options = useMemo<MultiPickerOption[]>(
        () =>
            channels
                .filter((channel) => channel.enabled && isChatChannel(channel))
                .flatMap((channel) =>
                    getSelectedChannelModels(channel).map((model) => ({
                        value: `${channel.id}${SEP}${model}`,
                        label: `${channel.name} · ${model}`,
                        keywords: `#${channel.id} ${channel.name} ${model}`,
                    })),
                ),
        [channels],
    );
    // 渠道被删/停用后，已选里对不上的项不算数，免得按钮上的次数对不上。
    const validTargets = useMemo(() => {
        const valid = new Set(options.map((option) => option.value));
        return targets.filter((target) => valid.has(target));
    }, [options, targets]);
    const preset = PRESETS.find((item) => item.kind === kind) ?? PRESETS[0];
    const prompt = kind === 'custom' ? customPrompt : preset.prompt;
    const count = validTargets.length;
    const createLabel = t('createCards', { count });
    const remaining = budget ? budget.remaining : null;
    const overBudget = remaining !== null && count > remaining;
    const disabledReason =
        !online ? t('offline') : remaining === null ? t('budgetUnknown') : count === 0
            ? t('pickModels')
            : kind === 'custom' && customPrompt.trim() === ''
              ? t('needPrompt')
              : overBudget
                ? t('tooMany', { remaining: remaining ?? 0, count })
                : '';

    const start = () => {
        if (disabledReason) {
            toast.warning(disabledReason);
            return;
        }
        createRound.mutate(
            {
                kind,
                ...(capable && autoRetryInvalid ? { auto_retry_invalid: true } : {}),
                reasoning_effort: reasoningEffort,
                prompt: kind === 'custom' ? customPrompt.trim() : undefined,
                targets: validTargets.map((target) => {
                    const at = target.indexOf(SEP);
                    return { channel_id: Number(target.slice(0, at)), model: target.slice(at + SEP.length) };
                }),
            },
            {
                onSuccess: (res) => {
                    onCreated(res.round_id);
                    setAutoRetryInvalid(false);
                    setExpanded(false);
                    toast.success(t('queuedCards', {count}));
                },
                onError: (error) => toast.error(t('commandUnknown'), { description: error instanceof Error ? error.message : String(error) }),
            },
        );
    };
    return (<>
            {hasHistory && (
                <button type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
                    className="flex min-h-12 w-full min-w-0 items-center gap-2 rounded-2xl bg-card px-4 text-sm md:hidden">
                    <Sparkles className="size-4 shrink-0 text-primary" />
                    <span className="shrink-0 font-semibold">{expanded ? t('collapse') : t('newRound')}</span>
                    <span className="min-w-0 flex-1 truncate text-left text-muted-foreground">{prompt.trim() || t(preset.kind)}</span>
                    <ChevronDown className={cn('size-4 shrink-0 transition-transform motion-reduce:transition-none', expanded && 'rotate-180')} />
                </button>
            )}
            <section className={cn('min-w-0 rounded-3xl bg-card p-4 md:p-6', hasHistory && !expanded && 'max-md:hidden')}>
                <div className="flex flex-col gap-4 lg:flex-row lg:items-start">
                    <div className="min-w-0 flex-1 space-y-2">
                        <div
                            role="group"
                            aria-label={t('topic')}
                            data-slot="seg-glide"
                            style={{ '--seg-n': PRESETS.length, '--seg-i': Math.max(0, PRESETS.findIndex((item) => item.kind === kind)), '--seg-pad': '2px', '--seg-radius': '9999px' } as CSSProperties}
                            className="grid w-full grid-cols-3 rounded-full bg-muted p-0.5"
                        >
                            <span aria-hidden="true" data-seg-pill="" />
                            {PRESETS.map((item) => (
                                <button
                                    key={item.kind}
                                    type="button"
                                    aria-pressed={kind === item.kind}
                                    onClick={() => setKind(item.kind)}
                                    className={cn(
                                        'relative min-w-0 truncate whitespace-nowrap rounded-full px-2 py-1.5 text-xs transition-colors max-md:min-h-11',
                                        kind === item.kind ? 'font-semibold text-foreground' : 'text-muted-foreground hover:text-foreground',
                                    )}
                                >
                                    {t(item.kind)}
                                </button>
                            ))}
                        </div>
                        <fieldset className="flex flex-wrap gap-2">
                            <legend className="mb-1 text-xs text-muted-foreground">{t('effort')}</legend>
                            {CREATIVE_EFFORT_OPTIONS.map(({ value }) => (
                                <button key={value} type="button" aria-pressed={reasoningEffort === value}
                                    onClick={() => setReasoningEffort(value)}
                                    className={cn('rounded-full border px-3 py-1 text-xs', reasoningEffort === value ? 'border-primary bg-primary/10 font-semibold text-primary' : 'border-border text-muted-foreground hover:bg-muted')}>
                                    {t(value)}
                                </button>
                            ))}
                        </fieldset>
                        {kind === 'custom' ? (
                            <div>
                                <textarea
                                    value={customPrompt}
                                    onChange={(event) => setCustomPrompt(event.target.value.slice(0, PROMPT_LIMIT))}
                                    maxLength={PROMPT_LIMIT}
                                    rows={3}
                                    placeholder={t('promptExample')}
                                    className="w-full resize-y rounded-xl border border-input bg-background px-4 py-2 font-mono text-base outline-none focus-visible:ring-2 focus-visible:ring-ring sm:text-sm"
                                />
                                <p className="text-right text-[11px] text-muted-foreground">{customPrompt.length} / {PROMPT_LIMIT}</p>
                            </div>
                        ) : (
                            <p data-slot="code-region" className="py-2 font-mono text-sm leading-5 [overflow-wrap:anywhere]">{prompt}</p>
                        )}
                    </div>
                    <div className="flex w-full flex-col gap-2 lg:w-72 lg:shrink-0">
                        <MultiPicker
                            value={validTargets}
                            onChange={setTargets}
                            options={options}
                            max={MAX_MODELS}
                            placeholder={options.length === 0 ? t('noModels') : t('pickModels')}
                            summary={count > 0 ? t('selected', {count}) : undefined}
                            searchPlaceholder={t('searchModels')}
                            disabled={options.length === 0}
                            ariaLabel={t('pickModels')}
                            className="w-full"
                        />
                        <Button
                            type="button"
                            className="h-11 w-full rounded-xl text-base font-semibold"
                            disabled={!!disabledReason || createRound.isPending}
                            onClick={start}
                            title={disabledReason || undefined}
                        >
                            {createRound.isPending ? <Loader2 className="size-4 animate-spin" /> : <Sparkles className="size-4" />}
                            <span data-slot="state-stack">
                                <span key={createLabel} data-state-label="">{createLabel}</span>
                                <span aria-hidden="true" data-ghost={t('createCards', {count: MAX_MODELS})} />
                            </span>
                        </Button>
                        {disabledReason && count > 0 && <p className="text-xs text-amber-700 dark:text-amber-400">{disabledReason}</p>}
                    </div>
                </div>
                <p className="mt-3 text-xs text-muted-foreground">
                    {[t('retention'), t('reserveNote'), budget ? t('budget', { remaining: budget.remaining, limit: budget.limit }) : '']
                        .map(part => part.replace(/[。.]+$/u, '').trim()).filter(Boolean).join(' · ')}
                </p>
                {capable && <details className="mt-2 text-sm">
                    <summary className="min-h-11 cursor-pointer">{t('advanced')}</summary>
                    <label className="flex min-h-11 items-center gap-2">
                        <Switch checked={autoRetryInvalid} onCheckedChange={setAutoRetryInvalid} aria-label={t('invalidOnce')} />
                        {t('invalidOnce')}
                    </label>
                </details>}
            </section>
    </>);
}
