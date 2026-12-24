'use client';

import { X } from 'lucide-react';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { ChannelType, useChannelList } from '@/api/endpoints/channel';
import type { RequestAuditRule } from '@/api/endpoints/request-audit';
import { useUserList } from '@/api/endpoints/user';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { Seg, chip } from '@/components/modules/user/components/ui-bits';
import { positiveTargetID, setTargetID, targetKinds, type RuleTargets, type TargetKind } from './rule-target-draft';
import { ruleTargetText } from './rule-target-text';

type Copy = ReturnType<typeof ruleTargetText>;
type Choice = { id: number; name: string };

// Same cached lists as the admin UI. Mount only for a targeted rule and expose just display names / IDs.
function TargetChoices({ copy, targets, onChange }: { copy: Copy; targets: RuleTargets; onChange: (targets: RuleTargets) => void }) {
    const users = useUserList();
    // The parent page already owns both queries; subscribe without another request or polling timer.
    const plans = useAccessPlanList({ enabled: false });
    const channels = useChannelList({ enabled: false });
    const businessTypes = [ChannelType.OpenAIChat, ChannelType.OpenAIResponse, ChannelType.Anthropic, ChannelType.Gemini,
        ChannelType.OpenAIEmbedding, ChannelType.CustomOpenAIChat];
    const choices: Record<TargetKind, Choice[]> = {
        user_ids: (users.data ?? []).map(({ id, username }) => ({ id, name: username })),
        plan_ids: (plans.data ?? []).map(({ id, display_name, slug }) => ({ id, name: display_name || slug })),
        channel_ids: (channels.data ?? []).flatMap(({ raw }) => businessTypes.includes(raw.type) ? [{ id: raw.id, name: raw.name }] : []),
    };
    const queries = { user_ids: users, plan_ids: plans, channel_ids: channels };
    return <fieldset className="mt-4 min-w-0 space-y-4">
        <legend className="text-xs text-muted-foreground">{copy.union}</legend>
        <p className="text-xs leading-5 text-muted-foreground">{copy.cloudOrder}</p>
        {targetKinds.map((kind) => {
            const ids = targets[kind] ?? [];
            const label = copy.kinds[kind];
            const names = new Map(choices[kind].map((item) => [item.id, item.name]));
            const display = (id: number) => names.get(id) ? `${names.get(id)} · #${id}` : `#${id}`;
            return <div key={kind} className="min-w-0">
                <SearchableSelect
                    className="w-full" value="" ariaLabel={label} placeholder={label} searchPlaceholder={copy.search}
                    emptyText={copy.noMatches} loading={queries[kind].isLoading}
                    options={choices[kind].filter(({ id }) => positiveTargetID(id) && !ids.includes(id))
                        .map(({ id }) => ({ value: String(id), label: display(id) }))}
                    onValueChange={(value) => onChange(setTargetID(targets, kind, Number(value), true))}
                />
                {queries[kind].isError && <p role="status" className="mt-1 text-xs text-muted-foreground">{copy.lookupFailed}</p>}
                {ids.length > 0 && <ul aria-label={label} className="mt-2 flex flex-wrap gap-2">
                    {ids.map((id) => <li key={id} className="min-w-0 max-w-full">
                        <button type="button" className={`${chip} max-w-full max-sm:min-h-11`} aria-label={`${copy.remove} · ${label} · ${display(id)}`}
                            onClick={() => onChange(setTargetID(targets, kind, id, false))}>
                            <span className="truncate">{display(id)}</span><X className="size-4 shrink-0" aria-hidden="true" />
                        </button>
                    </li>)}
                </ul>}
            </div>;
        })}
    </fieldset>;
}

export function RuleTargetEditor({ locale, targeted, onMode, targets, onTargets, rule, onError, invalid }: {
    locale: string; targeted: boolean; onMode: (targeted: boolean) => void;
    targets: RuleTargets; onTargets: (targets: RuleTargets) => void; rule: RequestAuditRule;
    onError: (policy: RequestAuditRule['on_error']) => void; invalid: boolean;
}) {
    const copy = ruleTargetText(locale);
    const review = targeted && !!rule.instructions.trim();
    const canSetError = review && rule.action === 'block';
    return <fieldset className="mt-4 min-w-0">
        <legend className="mb-2 text-xs font-medium text-muted-foreground">{copy.scope}</legend>
        <Seg<'shared' | 'targeted'>
            value={targeted ? 'targeted' : 'shared'} onChange={(v) => onMode(v === 'targeted')}
            options={[{ value: 'shared', label: copy.shared }, { value: 'targeted', label: copy.targeted }]}
        />
        {targeted && <TargetChoices copy={copy} targets={targets} onChange={onTargets} />}
        {invalid && <p role="alert" className="mt-2 text-xs text-destructive">{copy.needTarget}</p>}
        {review && <p className="mt-2 text-xs text-muted-foreground">{copy.review}</p>}
        {canSetError ? <fieldset className="mt-4 min-w-0">
            <legend className="mb-2 text-xs font-medium text-muted-foreground">{copy.onError}</legend>
            <Seg<'default' | 'allow' | 'block'>
                value={rule.on_error ?? 'default'} onChange={(v) => onError(v === 'default' ? undefined : v)}
                options={[{ value: 'default', label: copy.defaultError }, { value: 'allow', label: copy.allow }, { value: 'block', label: copy.block }]}
            />
        </fieldset> : rule.on_error ? <p className="mt-2 text-xs text-muted-foreground">{copy.inactiveError}</p> : null}
        {targeted && <p className="mt-2 text-xs text-muted-foreground">{copy.bounds}</p>}
    </fieldset>;
}
