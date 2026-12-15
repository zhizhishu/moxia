import { useChannelList } from '@/api/endpoints/channel';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { SearchableSelectOption } from '@/components/ui/searchable-select';
import { getSelectedChannelModels } from '../channel-utils';
import { mappingExposure, mappingInsights, modelIdentity, packRows, type Insight } from './model-mapping';
import type { FormContext } from './types';
import type { ModelSelection } from './useModelSelection';

export type MappingCatalog = {
    options: SearchableSelectOption[];
    insights: Map<number, Insight>;
    visible: string[];
    hidden: string[];
    paused: boolean;
};

export function useModelMappingCatalog(
    { formData, channelId, t }: FormContext,
    plans: readonly AccessPlan[],
    plansLoaded: boolean,
    { autoModels, fetchedModels, mappingRows }: ModelSelection,
): MappingCatalog {
    // 订阅现成清单，不为表单再发请求。没有方案快照时，不能把绑定中的渠道当成全局同池。
    const { data: items } = useChannelList({ enabled: false });
    const bound = new Set(formData.access_plan_ids);
    const active = plansLoaded ? plans.filter((plan) => plan.enabled && bound.has(plan.id)) : [];
    const members = new Set(active.flatMap((plan) => plan.member_channel_ids?.length
        ? plan.member_channel_ids : (plan.route_targets ?? []).map((target) => target.channel_id)));
    const peers = new Map<number, { id: number; name: string; selected: string[]; mapping: Record<string, string> }>();
    if (mappingRows.length) {
        for (const { raw } of items ?? []) {
            if (!raw.enabled || raw.id === channelId || !raw.model_mapping || (bound.size && !members.has(raw.id))) continue;
            peers.set(raw.id, {
                id: raw.id, name: raw.name, selected: getSelectedChannelModels(raw), mapping: raw.model_mapping,
            });
        }
    }

    const options: SearchableSelectOption[] = [];
    const seen = new Set<string>();
    for (const list of [autoModels, fetchedModels]) {
        const muted = list !== autoModels;
        const group = t(muted ? 'modelFetched' : 'modelSelected');
        for (const value of list) {
            const id = modelIdentity(value);
            if (!id || seen.has(id)) continue;
            seen.add(id);
            options.push({ value, label: value, group, muted });
        }
    }
    const paused = !formData.enabled || (plansLoaded && bound.size > 0 && active.length === 0 &&
        plans.filter((plan) => bound.has(plan.id)).length === bound.size);
    const { visible, hidden } = mappingExposure(autoModels, packRows(mappingRows));
    return {
        options, visible, hidden, paused,
        insights: mappingInsights(mappingRows, autoModels, channelId, paused ? [] : active, [...peers.values()]),
    };
}
