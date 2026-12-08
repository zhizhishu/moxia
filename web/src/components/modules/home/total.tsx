'use client';

import { motion } from 'motion/react';
import {
    Activity,
    MessageSquare,
    Clock,
    ArrowDownToLine,
    ChartColumnBig,
    Bot,
    ArrowUpFromLine,
    Rewind,
    DollarSign,
    FastForward,
    Percent
} from 'lucide-react';
import { useTranslations } from 'next-intl';
import { AnimatedNumber } from '@/components/common/AnimatedNumber';
import { EASING } from '@/lib/animations/fluid-transitions';
import { useHomeStatsTotal } from './use-home-stats';


export function Total() {
    const { data: statsTotalFormatted } = useHomeStatsTotal();
    const t = useTranslations('home.total');

    const cards = [
        {
            title: t('requestStats'),
            headerIcon: Activity,
            items: [
                {
                    label: t('requestCount'),
                    value: statsTotalFormatted?.request_count.formatted.value,
                    icon: MessageSquare,
                    color: 'text-primary',
                    bgColor: 'bg-primary/10',
                    unit: statsTotalFormatted?.request_count.formatted.unit
                },
                {
                    label: t('timeConsumed'),
                    value: statsTotalFormatted?.wait_time.formatted.value,
                    icon: Clock,
                    color: 'text-primary',
                    bgColor: 'bg-accent/10',
                    unit: statsTotalFormatted?.wait_time.formatted.unit
                }
            ]
        },
        {
            title: t('totalStats'),
            headerIcon: ChartColumnBig,
            items: [
                {
                    label: t('totalToken'),
                    value: statsTotalFormatted?.total_token.formatted.value,
                    icon: Bot,
                    color: 'text-primary',
                    bgColor: 'bg-chart-1/10',
                    unit: statsTotalFormatted?.total_token.formatted.unit
                },
                {
                    label: t('totalCost'),
                    value: statsTotalFormatted?.total_cost.formatted.value,
                    icon: DollarSign,
                    color: 'text-primary',
                    bgColor: 'bg-chart-2/10',
                    unit: statsTotalFormatted?.total_cost.formatted.unit
                }
            ]
        },
        {
            title: t('inputStats'),
            headerIcon: ArrowDownToLine,
            items: [
                {
                    label: t('inputTokens'),
                    value: statsTotalFormatted?.input_token.formatted.value,
                    icon: Rewind,
                    color: 'text-primary',
                    bgColor: 'bg-chart-3/10',
                    unit: statsTotalFormatted?.input_token.formatted.unit
                },
                {
                    label: t('inputCost'),
                    value: statsTotalFormatted?.input_cost.formatted.value,
                    icon: DollarSign,
                    color: 'text-primary',
                    bgColor: 'bg-chart-3/10',
                    unit: statsTotalFormatted?.input_cost.formatted.unit
                },
                {
                    label: t('cacheHitRate'),
                    value: statsTotalFormatted?.cache_hit_rate.formatted.value,
                    icon: Percent,
                    color: 'text-primary',
                    bgColor: 'bg-chart-5/10',
                    unit: statsTotalFormatted?.cache_hit_rate.formatted.unit
                }
            ]
        },
        {
            title: t('outputStats'),
            headerIcon: ArrowUpFromLine,
            items: [
                {
                    label: t('outputTokens'),
                    value: statsTotalFormatted?.output_token.formatted.value,
                    icon: FastForward,
                    color: 'text-primary',
                    bgColor: 'bg-chart-4/10',
                    unit: statsTotalFormatted?.output_token.formatted.unit
                },
                {
                    label: t('outputCost'),
                    value: statsTotalFormatted?.output_cost.formatted.value,
                    icon: DollarSign,
                    color: 'text-primary',
                    bgColor: 'bg-chart-4/10',
                    unit: statsTotalFormatted?.output_cost.formatted.unit
                }
            ]
        }
    ];

    return (
        <div className="grid grid-cols-2 gap-4 md:grid-cols-12">
            {cards.map((card, index) => (
                <motion.section
                    key={index}
                    className="col-span-1 flex min-w-0 flex-col gap-2 rounded-3xl bg-card border border-border p-3 text-card-foreground shadow-sm md:col-span-3 md:flex-row md:items-center md:gap-4 md:p-5"
                    initial={{ opacity: 0, y: 20, filter: 'blur(8px)' }}
                    animate={{ opacity: 1, y: 0, filter: 'blur(0px)' }}
                    transition={{
                        duration: 0.5,
                        ease: EASING.easeOutExpo,
                        delay: index * 0.08,
                    }}
                >
                    <div className="flex min-w-0 items-center gap-2 border-border/50 md:flex-col md:items-center md:justify-center md:gap-3 md:self-stretch md:border-r md:py-2 md:pr-4">
                        <card.headerIcon className="size-4 shrink-0" />
                        <h3 className="min-w-0 text-xs font-medium leading-tight md:text-sm md:[writing-mode:vertical-lr]">{card.title}</h3>
                    </div>

                    <div className="grid min-w-0 gap-2 md:flex md:flex-1 md:flex-col md:gap-4">
                        {card.items.map((item, idx) => (
                            <div
                                key={idx}
                                className="flex min-w-0 items-center gap-2 md:gap-3"
                            >
                                <div className={`flex size-6 shrink-0 items-center justify-center rounded-lg md:size-10 md:rounded-xl ${item.bgColor} ${item.color}`}>
                                    <item.icon className="size-4 md:size-5" />
                                </div>
                                <div className="flex min-w-0 flex-col">
                                    <span className="text-xs text-muted-foreground">{item.label}</span>
                                    <div className="flex items-baseline gap-1">
                                        <span className="text-base md:text-xl">
                                            <AnimatedNumber value={item.value} />
                                        </span>
                                        {item.unit && (
                                            <span className="text-xs text-muted-foreground md:text-sm">{item.unit}</span>
                                        )}
                                    </div>
                                </div>
                            </div>
                        ))}
                    </div>
                </motion.section>
            ))}
        </div>
    );
}
