'use client';

// 与脱敏共用方案矩阵和文案；这里只适配审查配置。
import type { AccessPlan } from '@/api/endpoints/access-plan';
import type { RequestAuditConfig } from '@/api/endpoints/request-audit';
import { PlanMatrixGrid } from '../../common/policy-scope/PlanMatrixGrid';
import { withPolicyScope } from '../../common/policy-scope/scope-logic';

type MatrixChannel = { id: number; name?: string };

export function ScopePlanMatrix({ draft, plans, channels, onSaveScope }: {
    draft: RequestAuditConfig; plans: AccessPlan[]; channels: MatrixChannel[];
    onSaveScope: (next: RequestAuditConfig) => void;
}) {
    return (
        <PlanMatrixGrid
            value={draft}
            plans={plans}
            channels={channels}
            onChange={(next) => onSaveScope(withPolicyScope(draft, next))}
        />
    );
}
