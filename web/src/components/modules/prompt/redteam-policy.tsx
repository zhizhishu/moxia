'use client';

import { useTranslations } from 'next-intl';
import { useAccessPlanList, type AccessPlan } from '@/api/endpoints/access-plan';
import { useRedTeamPolicyPreview } from '@/api/endpoints/redteam-lab';
import { Badge } from '@/components/ui/badge';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { cn } from '@/lib/utils';
import { planIDFromValue, runPlanBadge, sourceTags, sourceText } from './redteam-policy-format';

// 破甲实验 v1/v2 共用的「模拟方案」控件：一个下拉 + 紧贴其下的一行策略结论。
// 方案清单只读 useAccessPlanList 的缓存（和方案画布同键），不另建清单、不把档位名写死在前端。

const line = 'min-w-0 max-w-full break-words text-xs leading-5 text-muted-foreground';
const field = 'grid gap-1 text-xs font-medium text-muted-foreground';
const chip = 'inline-block min-w-0 max-w-full truncate rounded-md border border-hairline bg-raised px-1.5 py-0.5 text-[11px] leading-4 text-muted-foreground';

/** 活跃方案清单：与方案画布共用 ['access-plans','list'] 这一份 React Query 缓存。 */
export function useAccessPlans(): AccessPlan[] {
    return useAccessPlanList().data ?? [];
}

/** 下拉文案：display_name 优先，空/缺失退回 #id（不猜 slug 是给人看的名）。 */
function accessPlanLabel(plan: AccessPlan): string {
    return plan.display_name?.trim() || `#${plan.id}`;
}

/**
 * 模拟方案下拉 + 一行预览结论。
 * planId = 0 是「仅测渠道」基线：同样要预览，方案位写「仅渠道」。
 */
export function RedTeamPlanSimulation({ planId, onPlanChange, channelId, channelName, model }: {
    planId: number;
    onPlanChange: (planId: number) => void;
    channelId: number;
    channelName: string;
    model: string;
}) {
    const t = useTranslations('redteamPolicy');
    const plans = useAccessPlans();
    const selected = plans.find((plan) => plan.id === planId);
    return (
        <>
            <div className={field}>{t('planLabel')}
                <SearchableSelect
                    ariaLabel={t('planLabel')}
                    className="min-h-11 w-full rounded-xl"
                    value={String(planId)}
                    onValueChange={(next) => onPlanChange(planIDFromValue(next))}
                    options={[
                        { value: '0', label: t('planNone') },
                        ...plans.map((plan) => ({ value: String(plan.id), label: accessPlanLabel(plan), keywords: plan.slug })),
                    ]}
                />
            </div>
            <RedTeamPolicyLine
                planId={planId}
                planName={selected ? accessPlanLabel(selected) : `#${planId}`}
                channelId={channelId}
                channelName={channelName}
                model={model}
            />
        </>
    );
}

function RedTeamPolicyLine({ planId, planName, channelId, channelName, model }: {
    planId: number;
    planName: string;
    channelId: number;
    channelName: string;
    model: string;
}) {
    const t = useTranslations('redteamPolicy');
    // plan_id 0 就是 channel-only 基线，同样要预览；够不够格发请求只由 hook 的 guard 决定。
    const preview = useRedTeamPolicyPreview({ plan_id: planId, channel_id: channelId, model }, true);
    const channel = channelName.trim() || `#${channelId}`;
    if (channelId <= 0 || !model.trim()) return null;
    if (preview.isError) return <p className={cn(line, 'text-amber-600')}>{t('previewError')}</p>;
    const data = preview.data;
    if (!data) return <p className={line}>{t('previewLoading')}</p>;
    const sources = sourceText(data.prompt_sources);
    const prompts = data.prompt_count > 0
        ? `${t('hitSome', { count: data.prompt_count })}${sources ? t('sourcesTail', { sources }) : ''}`
        : t('hitNone');
    const redact = !data.redact_global_enabled ? t('redactGlobalOff') : data.redact_enabled ? t('redactOn') : t('redactSkipped');
    const audit = data.audit_enabled ? t('auditOn') : t('auditSkipped');
    return <p className={line}>{t('previewLine', {
        // 仅测渠道时方案位固定写「仅渠道」：不得用后端回来的 plan_name 冒充某一档。
        plan: planId <= 0 ? t('channelOnly') : (data.plan_name.trim() || planName),
        channel: data.channel_name.trim() || channel,
        prompts,
        redact,
        audit,
    })}</p>;
}

/** 运行记录上的方案徽章：plan_name 优先，缺失退回 #id，没有方案就是「仅渠道」。 */
export function RedTeamRunPlanBadge({ planId, planName, className }: { planId?: number; planName?: string; className?: string }) {
    const t = useTranslations('redteamPolicy');
    const badge = runPlanBadge(planId, planName);
    return <Badge variant={badge.channelOnly ? 'outline' : 'secondary'} className={cn('shrink-0', className)} title={badge.channelOnly ? undefined : badge.label}>
        {badge.channelOnly ? t('channelOnly') : badge.label}
    </Badge>;
}

/** 运行记录上命中的提示词来源：紧凑药丸、自动换行、长名截断但 title 里给全名。 */
export function RedTeamRunSources({ sources, className }: { sources?: string[]; className?: string }) {
    const tags = sourceTags(sources);
    if (!tags.length) return null;
    return <span className={cn('flex min-w-0 max-w-full flex-wrap gap-1', className)}>
        {tags.map((tag) => <span key={tag} title={tag} className={chip}>{tag}</span>)}
    </span>;
}
