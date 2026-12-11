'use client';

// 审查页的「整方案快捷卡矩阵」适配层：矩阵本体在 common/policy-scope/PlanMatrixGrid（Redact /
// 提示词规则共用同一份），这里只保留 riskAudit 的三语文案与审查页的入参形状（draft + saveScope）。
// 方案永远来自真实列表（新方案 / 改名方案自动出现），绝不硬编码 VIP / SVIP 这类档名。

import { useLocale } from 'next-intl';
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import { PlanMatrixGrid, type PlanMatrixCopy } from '../../common/policy-scope/PlanMatrixGrid';
import { withPolicyScope } from '../../common/policy-scope/scope-logic';
import { normalizePresetLocale } from './rule-presets';

const MATRIX_COPY: Record<'zh_hans' | 'zh_hant' | 'en', PlanMatrixCopy> = {
    zh_hans: {
        title: '整方案优先',
        hintGlobal: '全站模式：整块点击只切换「整方案排除」，全站审查会立即跟随；遗留的包含标记不参与判断。',
        hintChannels: '自定义范围：整块点击只切换「整方案包含」；渠道微调只写方案内渠道标记，排除始终优先。',
        globalOn: '全站审查中', globalOff: '− 已排除整方案',
        globalDetail: '整块点击只切换整方案排除，不改动其他组。',
        wholePlanOn: '整方案生效', wholePlanOff: '未选整方案', wholePlanBlocked: '整方案已被排除',
        planBlockedHint: '整方案排除优先；点整块只切换包含标记，不会解除排除。',
        allChannels: '全渠道 · 整方案包含', channelCount: (n) => `含 ${n} 个渠道`, noChannels: '尚未包含渠道',
        fineTune: '微调渠道',
        tagFollow: '跟随', tagChannelIn: '整渠道', tagPairIn: '方案内', tagNone: '未包含',
        tagPlanOut: '整方案排除', tagChannelOut: '整渠道排除', tagPairOut: '方案内排除',
        clickExcludeHint: '全站/整方案已包含：点渠道只切换「方案内渠道排除」（−），不动整方案与整渠道。',
        clickIncludeHint: '未整选方案：点渠道只切换「方案内渠道包含」（+），不动整方案与整渠道。',
        exclusionPriority: '排除优先：整方案、整渠道、方案内排除都会覆盖包含标记；按钮不会清除另一组。',
        showAll: (n) => `展开全部 ${n} 个渠道`, showLess: '收起渠道', noMembers: '该方案还没有真实渠道。',
    },
    zh_hant: {
        title: '整方案優先',
        hintGlobal: '全站模式：整塊點擊只切換「整方案排除」，全站審查會立即跟隨；既有的包含標記不參與判斷。',
        hintChannels: '自訂範圍：整塊點擊只切換「整方案包含」；渠道微調只寫方案內渠道標記，排除始終優先。',
        globalOn: '全站審查中', globalOff: '− 已排除整方案',
        globalDetail: '整塊點擊只切換整方案排除，不改動其他組。',
        wholePlanOn: '整方案生效', wholePlanOff: '未選整方案', wholePlanBlocked: '整方案已被排除',
        planBlockedHint: '整方案排除優先；點整塊只切換包含標記，不會解除排除。',
        allChannels: '全渠道 · 整方案包含', channelCount: (n) => `含 ${n} 個渠道`, noChannels: '尚未包含渠道',
        fineTune: '微調渠道',
        tagFollow: '跟隨', tagChannelIn: '整渠道', tagPairIn: '方案內', tagNone: '未包含',
        tagPlanOut: '整方案排除', tagChannelOut: '整渠道排除', tagPairOut: '方案內排除',
        clickExcludeHint: '全站/整方案已包含：點渠道只切換「方案內渠道排除」（−），不動整方案與整渠道。',
        clickIncludeHint: '未整選方案：點渠道只切換「方案內渠道包含」（+），不動整方案與整渠道。',
        exclusionPriority: '排除優先：整方案、整渠道、方案內排除都會覆蓋包含標記；按鈕不會清除另一組。',
        showAll: (n) => `展開全部 ${n} 個渠道`, showLess: '收起渠道', noMembers: '此方案還沒有真實渠道。',
    },
    en: {
        title: 'Plan shortcuts',
        hintGlobal: 'Global mode: the tile toggles whole-plan exclusions only; legacy include markers are ignored.',
        hintChannels: 'Custom scope: the tile toggles whole-plan includes only; channel chips write per-plan markers and exclusions win.',
        globalOn: 'Whole site under audit', globalOff: '− Plan excluded',
        globalDetail: 'The tile toggles the whole-plan exclusion only; other groups stay untouched.',
        wholePlanOn: 'Whole plan active', wholePlanOff: 'Whole plan not selected', wholePlanBlocked: 'Whole plan excluded',
        planBlockedHint: 'Plan exclusion wins; the tile only toggles the include marker and will not clear the exclusion.',
        allChannels: 'All channels · whole plan included', channelCount: (n) => `${n} channel${n === 1 ? '' : 's'} included`, noChannels: 'No channels included',
        fineTune: 'Channels',
        tagFollow: 'follow', tagChannelIn: 'whole channel', tagPairIn: 'per-plan', tagNone: 'not included',
        tagPlanOut: 'plan excluded', tagChannelOut: 'channel excluded', tagPairOut: 'per-plan excluded',
        clickExcludeHint: 'Global or whole plan included: a channel chip toggles only its per-plan exclusion (−).',
        clickIncludeHint: 'Whole plan not selected: a channel chip toggles only its per-plan include (+).',
        exclusionPriority: 'Exclusion wins over includes; buttons never clear another group.',
        showAll: (n) => `Show all ${n} channels`, showLess: 'Show fewer', noMembers: 'This plan has no real channels yet.',
    },
};

/** 审查页的矩阵文案（按页面语言挑一套；risk-scope 把同一份传给共享选择器）。 */
export function riskMatrixCopy(locale?: string): PlanMatrixCopy {
    return MATRIX_COPY[normalizePresetLocale(locale)];
}

type MatrixChannel = { id: number; name?: string };

export function ScopePlanMatrix({ draft, plans, channels, onSaveScope }: {
    draft: RequestAuditConfig; plans: AccessPlan[]; channels: MatrixChannel[];
    onSaveScope: (next: RequestAuditConfig) => void;
}) {
    const locale = useLocale();
    return (
        <PlanMatrixGrid
            value={draft}
            plans={plans}
            channels={channels}
            copy={riskMatrixCopy(locale)}
            onChange={(next) => onSaveScope(withPolicyScope(draft, next))}
        />
    );
}
