'use client';

import { Activity } from './activity';
import { Total } from './total';
import { StatsChart } from './chart';
import { Rank } from './rank';
import { ModelHealth } from './model-health';
import { CheckInCard } from './check-in';
import { CurrentUserLimits } from '../user/components/user-limits';
import { PageWrapper } from '@/components/common/PageWrapper';
import { useAuthStore } from '@/api/endpoints/user';

export function Home() {
    // 这些统计卡都是全站口径，后端对非管理员统一返回零值骨架。
    // 非管理员的首页只保留与本人相关的签到 / 限额卡，不渲染一排 0。
    const isAdmin = useAuthStore((state) => state.user?.role === 'admin');
    return (
        <PageWrapper className="h-full min-h-0 overflow-y-auto overscroll-contain space-y-6 pb-[calc(var(--mobile-nav-height)+1rem)] md:pb-4 rounded-t-3xl">
            {isAdmin ? <Total /> : null}
            <CheckInCard />
            <CurrentUserLimits />
            {isAdmin ? (
                <>
                    <Activity />
                    <ModelHealth />
                    <StatsChart />
                    <Rank />
                </>
            ) : null}
        </PageWrapper>
    );
}
