// 规则弹窗的「除这一条以外的规则」：编辑时排除自己，新建时**全体**参与 id 查重。
// 为什么新建不能排除自己：新建的默认 id 是 r{已有条数+1}，删掉 r2 再新建会默认成 r3——
// 若把「自己」从比对里去掉，默认 id 正好撞上已有 r3 也查不出来（默认值绕开重复校验）。

import type { RequestAuditRule } from '@/api/endpoints/request-audit';

export function ruleDialogOthers(mode: 'create' | 'edit', rule: RequestAuditRule, rules: RequestAuditRule[]): RequestAuditRule[] {
    return mode === 'edit' ? rules.filter((item) => item.id !== rule.id) : rules;
}
