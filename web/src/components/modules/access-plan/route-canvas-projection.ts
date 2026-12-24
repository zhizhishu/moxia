// 画布展示投影（纯函数，可直接 node --test）：
// groupedRouteTargets 给的是「规则全貌」——有目标行的、和一行目标都没有的都在里面；
// 这里只负责展示分流，绝不改草稿、排序、保存器与旧弹窗：
//   - boundRows：真有目标行的规则（停用的目标也是真线路）→ 主图 / 手机列表 / 三档视图 / 筛选
//   - unboundRows：一行目标都没有的规则 → 只进顶栏「待配渠道」入口，永远不冒充某个渠道的空行
// 渠道筛选只碰已绑定的目标：把空规则伪造成某渠道的空行、或把筛掉的线路当成待配，都是数据失真。
import type { RouteCanvasRow, RouteViewMode } from './flow-types';
import type { ChannelModelMapping, RouteTargetGroup } from './types';

export type RouteCanvasFilters = {
    viewMode: RouteViewMode;
    /** 按渠道看时选中的渠道 id（空串 = 全部渠道）。 */
    channelId: string;
    /** 按模型看时选中的请求模型（空串 = 全部模型）。 */
    model: string;
    query: string;
};

export const EMPTY_ROUTE_FILTERS: RouteCanvasFilters = { viewMode: 'all', channelId: '', model: '', query: '' };

export type UnboundEntry = {
    row: RouteTargetGroup;
    /** 命中当前搜索词或「按模型」筛选：入口里单独计数，列表里排前面并高亮。 */
    matched: boolean;
};

export type RouteRowSplit = {
    /** 真有目标行的规则（停用的目标照旧算线路）。 */
    boundRows: RouteTargetGroup[];
    /** 一行目标都没有的规则：只出现在顶栏待配渠道入口里。 */
    unboundRows: RouteTargetGroup[];
};

/** Display-only: a disabled channel cannot win a tier even if its saved target is on. */
export function withChannelState(rows: RouteTargetGroup[], channels: ReadonlyArray<{ id: number; enabled: boolean }>): RouteTargetGroup[] {
    const off = new Set(channels.filter((channel) => channel.enabled === false).map((channel) => channel.id));
    if (!off.size) return rows;
    return rows.map((row) => row.targets.some((target) => target.enabled && off.has(target.channel_id))
        ? { ...row, targets: row.targets.map((target) => off.has(target.channel_id) ? { ...target, enabled: false } : target) }
        : row);
}

/** 按原始 targets.length 分成两拨：这是唯一的分流口径，先分流再筛选。 */
export function splitRouteRows(rows: RouteTargetGroup[]): RouteRowSplit {
    const boundRows: RouteTargetGroup[] = [];
    const unboundRows: RouteTargetGroup[] = [];
    for (const row of rows) {
        if (row.targets.length > 0) boundRows.push(row);
        else unboundRows.push(row);
    }
    return { boundRows, unboundRows };
}

const channelFilterIdOf = (filters: RouteCanvasFilters): number | null => (
    filters.viewMode === 'channel' && filters.channelId ? Number(filters.channelId) : null
);
const modelFilterOf = (filters: RouteCanvasFilters): string => (
    filters.viewMode === 'mapping' && filters.model ? filters.model.trim().toLowerCase() : ''
);
const queryOf = (filters: RouteCanvasFilters): string => filters.query.trim().toLowerCase();

/**
 * 已绑定规则的三档视图 + 搜索筛选。口径与原来画布里的 filteredRows 完全一致，
 * 只是输入一定是「有目标行的行」，所以这里不再有「空行要不要留」的分支。
 * 命中整行时原样返回同一个引用；真的筛掉了目标才复制，并且把每个活下来的目标
 * 的原下标 / 原顺位（row.ranks?.[i] ?? i+1）一起带下去 —— 否则画布会拿新下标去读旧 ranks，
 * 把 [#77] 这种子集读成别人的顺位。
 */
export function filterBoundRows(
    boundRows: RouteCanvasRow[],
    filters: RouteCanvasFilters,
    channelNameByID: Map<number, string>,
): RouteCanvasRow[] {
    const channelFilterId = channelFilterIdOf(filters);
    const modelFilter = modelFilterOf(filters);
    const q = queryOf(filters);

    // 只保留 keep 里的下标：targets 与 ranks 同一次裁、同一次复制，不 mutate 原行。
    const narrow = (row: RouteCanvasRow, keep: number[]): RouteCanvasRow => ({
        ...row,
        ruleTargets: row.ruleTargets ?? row.targets,
        targets: keep.map((index) => row.targets[index]),
        ranks: keep.map((index) => row.ranks?.[index] ?? index + 1),
    });

    return boundRows.flatMap((row) => {
        const requestModel = row.requestModel.toLowerCase();
        if (modelFilter && requestModel !== modelFilter) return [];
        const keptIndexes = channelFilterId === null
            ? row.targets.map((_target, index) => index)
            : row.targets.flatMap((target, index) => (target.channel_id === channelFilterId ? [index] : []));
        // 这条规则没挂该渠道就是没东西可看——但它是「按渠道筛掉了」，不是「待配」。
        if (!keptIndexes.length) return [];
        if (!q || requestModel.includes(q)) {
            return [keptIndexes.length === row.targets.length ? row : narrow(row, keptIndexes)];
        }
        const matchedIndexes = keptIndexes.filter((index) => {
            const target = row.targets[index];
            const channelName = (channelNameByID.get(target.channel_id) ?? '').toLowerCase();
            return channelName.includes(q) || (target.upstream_model ?? '').toLowerCase().includes(q);
        });
        return matchedIndexes.length ? [narrow(row, matchedIndexes)] : [];
    });
}

/** 渠道里的模型重定向带（只读）：跟着三档视图与搜索收窄，与路由行互不影响。 */
export function filterChannelMappings(
    channelMappings: ChannelModelMapping[],
    filters: RouteCanvasFilters,
): ChannelModelMapping[] {
    const channelFilterId = channelFilterIdOf(filters);
    const modelFilter = modelFilterOf(filters);
    const q = queryOf(filters);

    return channelMappings.filter((mapping) => {
        if (channelFilterId !== null && mapping.channelId !== channelFilterId) return false;
        if (modelFilter && mapping.fromModel.toLowerCase() !== modelFilter) return false;
        if (!q) return true;
        return (
            mapping.fromModel.toLowerCase().includes(q)
            || mapping.toModel.toLowerCase().includes(q)
            || mapping.channelName.toLowerCase().includes(q)
        );
    });
}

/**
 * 顶栏待配入口的条目：永远列出全部待配规则（渠道筛选一个都不动），
 * 只把「搜索 / 按模型」命中的排到前面并标 matched——这样入口计数、命中高亮与
 * 「所有模型都能从这里打开」三件事同时成立。
 */
export function unboundEntries(
    unboundRows: RouteTargetGroup[],
    filters: RouteCanvasFilters,
): UnboundEntry[] {
    const modelFilter = modelFilterOf(filters);
    const q = queryOf(filters);
    return unboundRows
        .map((row) => {
            const requestModel = row.requestModel.toLowerCase();
            // 与已绑定规则同一口径：选了模型又输入搜索词时，两个条件要同时成立才算命中
            // （只选模型 / 只搜索时各自单独生效）；渠道筛选一个待配都不移。
            const matched = (modelFilter || q)
                ? (!modelFilter || requestModel === modelFilter) && (!q || requestModel.includes(q))
                : false;
            return { row, matched };
        })
        .sort((a, b) => Number(b.matched) - Number(a.matched));
}

/** 入口里「命中当前搜索 / 模型筛选」的条数；0 表示不用额外说一句。 */
export function matchedUnboundCount(entries: UnboundEntry[]): number {
    return entries.reduce((sum, entry) => sum + (entry.matched ? 1 : 0), 0);
}
