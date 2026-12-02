import { useLayoutEffect, useRef, useState, type ComponentType } from 'react';
import type { ChipFilter } from '../audit/types';

export type ModelToolbarProps = {
    channelId?: number;
    models: string[];
    query: string;
    setQuery: (v: string) => void;
    filter: ChipFilter;
    setFilter: (v: ChipFilter) => void;
};
export type EnabledModelsProps = {
    channelId?: number;
    models: string[];
    query: string;
    filter: ChipFilter;
    expanded: boolean;
    onToggleExpand: () => void;
    onRemove: (model: string) => void;
};
export type ModelAuditComponents = {
    EnabledModelsToolbar: ComponentType<ModelToolbarProps>;
    EnabledModelsWithAudit: ComponentType<EnabledModelsProps>;
};

export function useModelChipCollapse({ models, query, filter, expanded }: EnabledModelsProps, shown: unknown[]) {
    const wrapRef = useRef<HTMLDivElement>(null);
    const [needsExpand, setNeedsExpand] = useState(false);
    const collapse = !expanded && !query.trim() && filter === 'all';
    useLayoutEffect(() => {
        const el = wrapRef.current;
        if (!el) return;
        if (!collapse) {
            el.style.maxHeight = '';
            el.style.overflow = '';
            setNeedsExpand(false);
            return;
        }
        const badges = Array.from(el.querySelectorAll<HTMLElement>('[data-slot=badge]'));
        if (badges.length === 0) {
            el.style.maxHeight = '';
            setNeedsExpand(false);
            return;
        }
        const tops = [...new Set(badges.map((b) => b.offsetTop))].sort((a, b) => a - b);
        if (tops.length <= 2) {
            el.style.maxHeight = '';
            el.style.overflow = '';
            setNeedsExpand(false);
            return;
        }
        const h = tops[2]! - tops[0]!;
        el.style.maxHeight = `${Math.max(h - 4, 1)}px`;
        el.style.overflow = 'hidden';
        setNeedsExpand(true);
    }, [collapse, shown, models.length, query, filter, expanded]);
    return { wrapRef, needsExpand };
}
