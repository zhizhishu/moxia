import type { RedTeamV2CaseSpec } from '@/api/endpoints/redteam-lab-v2';

// V2 案例草稿的纯整理：可变版本快照 +「标签输入框原文 ↔ 数组」的换算。
// 标签输入框必须保留用户原文（尾逗号、空格不能被吞），只在失焦、保存或判脏时才解析。

/** 标签输入框原文 → 数组：逗号分隔、去空、最多八个（只在失焦/保存/判脏时调用）。 */
export function parseTags(raw: string): string[] {
    return raw.split(',').map((tag) => tag.trim()).filter(Boolean).slice(0, 8);
}

/** 标签数组 → 输入框原文。 */
export const caseTagsText = (tags: string[]): string => tags.join(', ');

/** 原文解析后和草稿里的标签是否已经不同；尾逗号/尾空格不算改动。 */
export const caseTagsDirty = (raw: string, tags: string[]): boolean => parseTags(raw).join('\n') !== tags.join('\n');

/** 提交快照：草稿 + 已经解析好的标签，保存慢也不会把刚敲的标签丢掉。 */
export function caseSubmitSnapshot(item: RedTeamV2CaseSpec, rawTags: string): RedTeamV2CaseSpec {
    return { ...item, tags: parseTags(rawTags) };
}
