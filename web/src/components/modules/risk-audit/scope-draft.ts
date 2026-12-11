// 审查范围（off / global / channels + 三组排除）的兼容层。
//
// 纯逻辑已经搬进 components/common/policy-scope/scope-labels.ts（Redact / 提示词规则共用同一份），
// 本文件只做显式命名转出（不用 `export *`）：审查页与既有测试仍从 './scope-draft' 取同样的名字，
// 函数签名全部泛化到「带范围字段的对象」，所以 RequestAuditConfig 原样可传、不需要任何 cast。
//
// 口径（未变）：包含 = 方案 / 渠道 / 方案内渠道（后端取并集）；排除同样三组且**永远优先**；
// 标签一律「类型·真实名称/ID」，查不到名字就只显示 ID，绝不硬编码档名。

export type {
    ScopeTargets, ScopeRefKind, ScopeRef, ScopeLookups, ScopeTranslate, ScopeRefPart,
} from '../../common/policy-scope/scope-labels';

export {
    comboOf, planRef, channelRef, comboRef, parseScopeIDs, scopeRefs, scopeTargets, scopeExcludeTargets,
    withScopeTargets, withScopeExcludeTargets, toggleScopeTarget, sameScopeRef, scopeHasTarget, addScopeTarget,
    channelLabel, planLabel, refLabel, refsLabel, refParts, refExcluded, scopeFullyExcluded, orderedComboChannels,
    scopePreviewText, showsExcludePriority,
} from '../../common/policy-scope/scope-labels';
