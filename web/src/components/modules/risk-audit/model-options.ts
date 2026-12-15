import type { SearchableSelectOption } from '@/components/ui/searchable-select';
import { lookupOne, modelIdentity } from '../channel/form/model-mapping';

type Config = {
    probe: string;
    chosen: string;
    excludeModeration: boolean;
    aliasLabel: string;
    directLabel: string;
};

export type AuditModels = {
    options: SearchableSelectOption[];
    upstream?: string;
    stale: boolean;
};

// 管理员仍可选底模和探测名。命中别名后只检查该映射的授权，不能再把 RHS 当别名。
export function buildChannelModelOptions(
    selected: readonly string[], mapping: Record<string, string> | undefined, cfg: Config,
): AuditModels {
    const map = mapping ?? {};
    const enabled = new Set(selected.map(modelIdentity).filter(Boolean));
    const options: SearchableSelectOption[] = [];
    const seen = new Set<string>();
    const chosen = cfg.chosen.trim();
    const direct = [cfg.probe, ...selected].map((name) => name.trim()).filter(Boolean);
    const directIds = new Set(direct.map(modelIdentity));
    let upstream: string | undefined;

    const add = (name: string) => {
        const value = name.trim();
        if (!value || seen.has(value)) return;
        const hit = lookupOne(map, value);
        if (hit ? !enabled.has(modelIdentity(hit.upstream)) : !directIds.has(modelIdentity(value))) return;
        const wire = hit?.upstream ?? value;
        if (cfg.excludeModeration && /^omni-moderation-/i.test(wire)) return;
        const group = hit ? cfg.aliasLabel : cfg.directLabel;
        options.push({ value, label: value, group, badge: group, keywords: wire });
        seen.add(value);
        if (value === chosen) upstream = wire;
    };
    for (const key of Object.keys(map)) add(key);
    for (const value of direct) add(value);
    // 保留旧配置原拼法，包括大小写回退；无效时只回显，不把它当作可选项。
    add(chosen);
    const stale = Boolean(chosen && !upstream);
    if (stale) options.push({ value: chosen, label: chosen, disabled: true, muted: true });
    return { options, upstream, stale };
}
