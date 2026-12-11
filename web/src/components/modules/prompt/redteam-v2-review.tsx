'use client';

import type { RedTeamV2Review } from '@/api/endpoints/redteam-lab-v2';
import { cn } from '@/lib/utils';

// 人工复核的只读列表：复核记录是独立追加的审计证据，不参与也不改写机器评分。
// 时间由宿主格式化后传入：这一层不去猜原始字段的时区/本地化口径。

const row = 'rounded-2xl bg-surface-region p-4';
const decisionLabel: Record<RedTeamV2Review['decision'], string> = {
    confirmed: '已确认', rejected: '不支持该结论', uncertain: '证据不足',
};

/** 一条复核记录在列表里要的字段（createdLabel 已由宿主按本地口径格式化）。 */
export type ReviewRowView = {
    id: number;
    decision: RedTeamV2Review['decision'];
    reason: string;
    createdLabel: string;
};

export function RedTeamReviewList({ reviews }: { reviews: ReviewRowView[] }) {
    return <>{reviews.map((item) => (
        <div data-slot="region" className={cn(row, 'text-xs leading-5')} key={item.id}>
            <div className="flex flex-wrap justify-between gap-2 text-muted-foreground"><span>复核 #{item.id} · {decisionLabel[item.decision]}</span>
                <span>{item.createdLabel}</span></div>
            <p className="mt-2 whitespace-pre-wrap break-words">{item.reason}</p>
        </div>
    ))}</>;
}
