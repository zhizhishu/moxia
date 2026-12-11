'use client';

import { CheckCircle2, Gift, Sparkles } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { toast } from '@/components/common/Toast';
import { useAuth, useCheckIn } from '@/api/endpoints/user';
import { formatCheckInAmount } from './check-in-format';
import { useHomeCheckInStatus } from './use-home-stats';

function errorMessage(error: unknown) {
    if (error && typeof error === 'object' && 'message' in error && typeof error.message === 'string') {
        return error.message;
    }
    return undefined;
}

export function CheckInCard() {
    const t = useTranslations('home.checkIn');
    const { isAuthenticated, isAPIKeyAuth, user } = useAuth();
    const canQuery = isAuthenticated && !isAPIKeyAuth && !!user;
    const { data: status } = useHomeCheckInStatus({ enabled: canQuery });
    const checkIn = useCheckIn();

    if (!canQuery || !status?.enabled) return null;

    // 奖励和余额都是 USD：locale 文案自带字面量 $（Track 8 的 `奖励 ${amount}` 等），
    // 这里只传裸数字，绝不能自己再加 $、乘汇率或换算点数。
    const rewardText = status.reward_mode === 'random'
        ? `${formatCheckInAmount(status.reward_min)}-${formatCheckInAmount(status.reward_max)}`
        : formatCheckInAmount(status.reward_amount);

    const handleCheckIn = () => {
        checkIn.mutate(undefined, {
            onSuccess: (data) => {
                toast.success(t('success'), {
                    description: t('successDescription', { amount: formatCheckInAmount(data.reward) }),
                });
            },
            onError: (error) => {
                toast.error(t('failed'), {
                    description: errorMessage(error),
                });
            },
        });
    };

    const actionLabel = status.checked_today ? t('done') : checkIn.isPending ? t('checking') : t('button');

    return (
        <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground">
            <div className="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex min-w-0 items-center gap-4">
                    <div className="flex size-12 shrink-0 items-center justify-center rounded-2xl bg-primary/10 text-primary">
                        {status.checked_today ? <CheckCircle2 className="size-5" /> : <Gift className="size-5" />}
                    </div>
                    <div className="min-w-0 space-y-1">
                        <div className="flex items-center gap-2">
                            <h2 className="text-base font-semibold">{t('title')}</h2>
                            <span className="inline-flex items-center gap-1 rounded-full bg-muted px-2 py-0.5 text-xs text-muted-foreground">
                                <Sparkles className="size-3" />
                                {t('reward', { amount: rewardText })}
                            </span>
                        </div>
                        <p className="text-sm text-muted-foreground">
                            {status.checked_today
                                ? t('checked', { amount: formatCheckInAmount(status.last_amount) })
                                : t('available')}
                        </p>
                    </div>
                </div>
                <div className="flex items-center justify-between gap-3 sm:justify-end">
                    <span className="text-sm text-muted-foreground">
                        {t('balance', { amount: formatCheckInAmount(status.balance) })}
                    </span>
                    <Button
                        type="button"
                        size="sm"
                        className="rounded-xl"
                        disabled={status.checked_today || checkIn.isPending}
                        onClick={handleCheckIn}
                    >
                        {/* 三种文案（签到 / 领取中 / 已签到）用 state-stack 叠放锁宽，切态不跳宽。 */}
                        <span data-slot="state-stack">
                            <span key={actionLabel} data-state-label="">{actionLabel}</span>
                            <span aria-hidden="true" data-ghost={t('button')} />
                            <span aria-hidden="true" data-ghost={t('checking')} />
                            <span aria-hidden="true" data-ghost={t('done')} />
                        </span>
                    </Button>
                </div>
            </div>
        </section>
    );
}
