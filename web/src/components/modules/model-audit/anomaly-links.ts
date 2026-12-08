'use client';

import { toast } from '@/components/common/Toast';
import { useLogPresetStore } from '@/components/modules/log/log-preset';
import { useNavStore } from '@/components/modules/navbar/nav-store';

const DAY_MS = 24 * 60 * 60 * 1000;

function dateInput(value: Date): string {
    const pad = (n: number) => String(n).padStart(2, '0');
    return `${value.getFullYear()}-${pad(value.getMonth() + 1)}-${pad(value.getDate())}`;
}

/**
 * 「用量对不上」不是一条能单独打开的报告，线索全在日志里。
 *
 * 所以点那条提示不是装饰：跳到日志页，把异常对应的模型和窗口天数一起带过去，
 * 并用 toast 说清楚「现在看到的是筛过的记录」。筛选只影响这一次跳转，
 * 日志页挂载时读一次就清掉（log-preset 的既有约定），之后用户自己改筛选。
 */
export function openAnomalyLogs(model: string, days: number, now: Date = new Date()): void {
    const span = Number.isFinite(days) ? Math.max(1, Math.round(days)) : 7;
    const endDate = dateInput(now);
    const startDate = dateInput(new Date(now.getTime() - (span - 1) * DAY_MS));
    const range = { startDate, endDate };
    if (!model) {
        useLogPresetStore.getState().setPreset(range);
        useNavStore.getState().setActiveItem('log');
        toast.warning('没有可用的模型名，已跳到日志页按时间筛选（未按模型过滤）');
        return;
    }
    useLogPresetStore.getState().setPreset({ model, ...range });
    useNavStore.getState().setActiveItem('log');
    toast.info(`已跳到日志页：只按模型「${model}」筛选`, {
        description: `近 ${span} 天该模型的记录已筛好；其他模型的线索不在这次结果里，要全看请清空模型筛选。`,
    });
}
