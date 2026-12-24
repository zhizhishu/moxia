import { normalizePresetLocale, type PresetLocale } from './rule-presets';
import type { TargetKind } from './rule-target-draft';

type TargetText = {
    scope: string; shared: string; targeted: string; union: string; cloudOrder: string; needTarget: string;
    kinds: Record<TargetKind, string>; search: string; noMatches: string; remove: string;
    onError: string; defaultError: string; allow: string; block: string; bounds: string;
    inactiveError: string; review: string; lookupFailed: string;
};

const copy: Record<PresetLocale, TargetText> = {
    zh_hans: {
        scope: '规则范围', shared: '公共审查范围', targeted: '指定目标', union: '匹配任一所选目标',
        cloudOrder: '匹配任一所选目标的请求按已开启的云端审查顺序检查，其他请求不因此扩大审查范围。',
        needTarget: '请至少选择一个用户、方案或业务渠道。', kinds: { user_ids: '用户', plan_ids: '方案', channel_ids: '业务渠道' },
        search: '按名称或 ID 搜索', noMatches: '没有匹配项', remove: '移除', onError: '决策失败时',
        defaultError: '默认：放行', allow: '放行', block: '拦截', bounds: '全局关闭时不审查，仅观察时不拦截。明确排除的流量仍不审查。',
        inactiveError: '此错误策略已保留，仅在定向自然语言拦截规则中生效。', review: '决策开启时，匹配请求始终送审',
        lookupFailed: '列表暂时不可用，已选 ID 保留。',
    },
    zh_hant: {
        scope: '規則範圍', shared: '公共審查範圍', targeted: '指定目標', union: '符合任一所選目標',
        cloudOrder: '符合任一所選目標的請求按已啟用的雲端審查順序檢查，其他請求不因此擴大審查範圍。',
        needTarget: '請至少選擇一個使用者、方案或業務渠道。', kinds: { user_ids: '使用者', plan_ids: '方案', channel_ids: '業務渠道' },
        search: '依名稱或 ID 搜尋', noMatches: '沒有符合項目', remove: '移除', onError: '決策失敗時',
        defaultError: '預設：放行', allow: '放行', block: '攔截', bounds: '全域關閉時不審查，僅觀察時不攔截。明確排除的流量仍不審查。',
        inactiveError: '此錯誤策略已保留，僅在定向自然語言攔截規則中生效。', review: '啟用決策時，符合的請求一律送審',
        lookupFailed: '清單暫時無法使用，已選 ID 會保留。',
    },
    en: {
        scope: 'Rule scope', shared: 'Shared audit scope', targeted: 'Specific targets', union: 'Match any selected target',
        cloudOrder: 'Requests matching any selected target follow the enabled cloud review stages in order; other requests are not added to the audit scope.',
        needTarget: 'Select at least one user, plan, or business channel.', kinds: { user_ids: 'User', plan_ids: 'Plan', channel_ids: 'Business channel' },
        search: 'Search by name or ID', noMatches: 'No matches', remove: 'Remove', onError: 'If the decision fails',
        defaultError: 'Default: allow', allow: 'Allow', block: 'Block', bounds: 'Turning auditing off skips review. Observe mode never blocks. Explicit exclusions still apply.',
        inactiveError: 'This error policy is kept but only applies to targeted blocking rules with instructions.', review: 'Always review matching requests when decisions are enabled',
        lookupFailed: 'List unavailable. Selected IDs are retained.',
    },
};

export function ruleTargetText(locale: string): TargetText {
    return copy[normalizePresetLocale(locale)];
}
