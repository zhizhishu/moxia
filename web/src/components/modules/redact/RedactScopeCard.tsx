'use client';

/** ③ 脱敏范围卡：方案 × 渠道的保护范围是脱敏的唯一范围来源（旧版每渠道开关只在还没存过时兜底）。
 *  控件全部复用 common/policy-scope 的共享选择器；本层只管草稿 / 保存 / 撤销与几条状态提示：
 *    - 范围没读到就不让改：未加载时选择器锁住、不给动作行，出错只给一条提示 + 重试；
 *    - legacy_derived：后端是按旧版渠道开关推的，一键保存就把它钉成显式范围；
 *    - 总开关关着：范围照样能存，但当下不生效（一条安静的琥珀行，不另设开关）。
 */

import { useMemo, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Layers } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Surface } from '@/components/ui/surface';
import { toast } from '@/components/common/Toast';
import { getApiErrorMessage } from '@/api/error-message';
import { useAccessPlanList } from '@/api/endpoints/access-plan';
import { useChannelList } from '@/api/endpoints/channel';
import { useRedactScope, useSaveRedactScope } from '@/api/endpoints/redact';
import {
    PlanChannelScopePicker, normalizePolicyScope,
    type PolicyScope, type ScopeChannel, type ScopePlan,
} from '../../common/policy-scope';
import { redactScopeKey } from './redact-scope';

export function RedactScopeCard({ masterEnabled }: { masterEnabled: boolean }) {
    const t = useTranslations('redact');
    const {
        data: saved, isSuccess: scopeLoaded, isError: scopeFailed, isFetching: scopeFetching, refetch: refetchScope,
    } = useRedactScope();
    const { data: planList, isSuccess: plansLoaded } = useAccessPlanList();
    const { data: channelList, isSuccess: channelsLoaded } = useChannelList();
    const saveScope = useSaveRedactScope();

    const savedScope = useMemo(() => normalizePolicyScope(saved), [saved]);
    const savedKey = useMemo(() => redactScopeKey(savedScope), [savedScope]);
    // 草稿从服务端值起步：服务端变了（首帧、重新取数、保存回写）而草稿没被动过就跟着同步，
    // 已经改过的草稿留着不动——后台刷新不许悄悄盖掉用户的编辑。
    const [draft, setDraft] = useState<PolicyScope>(savedScope);
    const [baselineKey, setBaselineKey] = useState(savedKey);
    if (baselineKey !== savedKey) {
        const pristine = redactScopeKey(draft) === baselineKey;
        setBaselineKey(savedKey);
        if (pristine) setDraft(savedScope);
    }
    const dirty = redactScopeKey(draft) !== savedKey;
    const saving = saveScope.isPending;
    const saveLabel = saving ? t('toast.saving') : saveScope.isError ? t('toast.retrySave') : t('scopeCard.save');
    // 动作行只在范围真的读到、而且有理由保存时出现：草稿改过，或者旧版推导还没被钉成显式范围
    // （后者 pristine 也必须能存——否则后端永远拿旧渠道开关继续兜底）。
    const showActions = scopeLoaded && (dirty || Boolean(saved?.legacy_derived));

    const plans = useMemo<ScopePlan[]>(
        () => (planList ?? []).map((plan) => ({
            id: plan.id,
            display_name: plan.display_name,
            member_channel_ids: plan.member_channel_ids,
        })),
        [planList],
    );
    const channels = useMemo<ScopeChannel[]>(
        () => (channelList ?? []).map(({ raw }) => ({ id: raw.id, name: raw.name, enabled: raw.enabled })),
        [channelList],
    );

    const save = () =>
        saveScope.mutate(draft, {
            onSuccess: () => toast.success(t('toast.saved')),
            onError: (error) => toast.error(t('toast.saveFailed'), { description: getApiErrorMessage(error) }),
        });

    return (
        <Surface>
            <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2">
                <Layers className="size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <h2 className="min-w-0 truncate text-sm font-semibold text-foreground">{t('scopeCard.title')}</h2>
                {saved?.legacy_derived ? (
                    <span className="shrink-0 rounded-full bg-amber-500/10 px-2 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                        {t('scopeCard.legacyChip')}
                    </span>
                ) : null}
            </div>

            {scopeFailed ? (
                <div role="alert" className="mt-6 flex min-w-0 max-w-full flex-wrap items-center gap-2 text-sm text-destructive">
                    <span className="min-w-0 break-words">{t('scopeCard.loadFailed')}</span>
                    <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="ml-auto"
                        disabled={scopeFetching}
                        onClick={() => void refetchScope()}
                    >
                        {t('scopeCard.retry')}
                    </Button>
                </div>
            ) : (
                <PlanChannelScopePicker
                    mode="gateway"
                    className="mt-6"
                    value={draft}
                    onChange={setDraft}
                    plans={plans}
                    channels={channels}
                    lookupsReady={plansLoaded && channelsLoaded}
                    disabled={saving || !scopeLoaded}
                />
            )}

            {showActions ? (
                <div className="mt-4 flex min-w-0 flex-wrap items-center gap-2">
                    <Button type="button" onClick={save} disabled={saving} aria-busy={saving}>
                        <span data-slot="state-stack">
                            <span key={saveLabel} data-state-label="">{saveLabel}</span>
                            <span aria-hidden="true" data-ghost={t('scopeCard.save')} />
                            <span aria-hidden="true" data-ghost={t('toast.saving')} />
                            <span aria-hidden="true" data-ghost={t('toast.retrySave')} />
                        </span>
                    </Button>
                    {dirty ? (
                        <Button type="button" variant="outline" onClick={() => setDraft(savedScope)} disabled={saving}>
                            {t('scopeCard.revert')}
                        </Button>
                    ) : null}
                </div>
            ) : null}

            {!masterEnabled ? (
                <p className="mt-4 min-w-0 max-w-full break-words text-[11px] leading-5 text-amber-700 dark:text-amber-400">
                    {t('scopeCard.inactiveHint')}
                </p>
            ) : null}
        </Surface>
    );
}
