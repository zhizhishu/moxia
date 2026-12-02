'use client';

import { Dices, Radar, Wifi } from 'lucide-react';
import type { LucideIcon } from 'lucide-react';
import type { ApiError } from '@/api/types';
import { type AuditFinding, type AuditProbeId, type AuditProbeResult, type AuditVerdict, type AuditViewReport } from '@/api/endpoints/model-audit';
import { sanitizeChannelTestError } from '@/lib/channel-test';
import { differentialCalibrated, evidenceKeyLabel, evidenceValueText, isDifferentialResult, probeShortLabel } from './v6';

export type RowTone = 'pass' | 'warn' | 'info' | 'fail' | 'skip';
export type PageState = 'idle' | 'running' | 'report' | 'error' | 'cancelling' | 'cancelled';

/** 后端会写的风险档位。不在名单里 = 报告没存下结论（历史空对象/脏数据）。 */
export const KNOWN_VERDICTS: readonly string[] = ['none', 'low', 'medium', 'high', 'unknown'];

// 队列项状态。故意只有四态，且 done/failed 是终态——队列跑完不会自动重排，
// 想再来一次由用户重新加入。skipped 表示轮到它之前队列就被用户停了。
export type QueueState = 'pending' | 'running' | 'done' | 'failed' | 'skipped';
export type AuditQueueItem = {
    // key 用 渠道ID::模型名，同一个模型在同一渠道不会重复入队（避免误点两次花两份钱）。
    key: string;
    channelId: number;
    channelName: string;
    model: string;
    state: QueueState;
    // error 只在 state=failed 时有值，给用户看失败原因（已脱敏）。
    error?: string;
};

export type ProbeMeta = {
    id: AuditProbeId;
    name: string;
    hint: string;
    desc: string;
    icon: LucideIcon;
};


export const PROBES: ProbeMeta[] = [
    { id: 'liveness', name: '连通', hint: '1次', desc: '看渠道能不能正常回话', icon: Wifi },
    // 名字直接读 v6 的短名表：两处各写一遍就会漂（这一行以前叫「用量虚报」，
    // 而任务卡片、后端文档都叫「用量差分」）。desc 只说它查什么，不下结论。
    { id: 'token_delta', name: probeShortLabel('token_delta'), hint: '2次', desc: '输入用量差分，仅对已标定家族有效', icon: Radar },
    // 随机数指纹：要发三道题、每题几百个整数，是整套检测里最贵的一条，
    // 所以单独标"高开销"，让用户在勾选前就知道代价。
    { id: 'fingerprint', name: '模型指纹', hint: '3次', desc: '按取值习惯比对参考库，看最像谁', icon: Dices },
];

export const QUICK_IDS: AuditProbeId[] = ['liveness', 'token_delta'];
export const FULL_IDS: AuditProbeId[] = [...QUICK_IDS, 'fingerprint'];

export type DisplayRow = {
    meta: ProbeMeta;
    tone: RowTone;
    status: string;
    result?: AuditProbeResult;
    findings: AuditFinding[];
    /** 不适用/证据不足时后端给的原因码（渲染时走 probeReasonLabel 翻人话，认不出的原样露出）。 */
    reason?: string;
    /** 证据不足（未认证）标记：headline 据此不再谎称“未见需要复核项”。 */
    insufficient?: boolean;
};

export function apiErrorMessage(error: unknown): string | undefined {
    return (error as ApiError | undefined)?.message;
}

/** 主动检测来源 → 人话（三语键）；未知来源如实标注。 */
export function triggerLabel(trigger: string, t: (key: string) => string): string {
    const value = trigger.trim();
    if (value === 'manual') return t('sourceManual');
    if (value === 'schedule') return t('sourceSchedule');
    if (value === 'echo_mismatch') return t('sourceEcho');
    return t('sourceUnknown');
}

/** 后端不适用/不足原因：读 not_applicable_reason，兼容旧字段名 reason。 */
export function rowReason(data: Record<string, unknown>): string | undefined {
    const value = data.not_applicable_reason ?? data.reason;
    return typeof value === 'string' ? value : undefined;
}

/**
 * 「后端声明过不适用」只认非空字符串：null / 空串 / 纯空白都不算声明。
 *
 * 只判 not_applicable_reason 这一个键：旧字段名 reason 是展示用的补充说明，
 * 它单独出现不代表后端声明了不适用（证据不足的样本也带 reason）。
 */
export function hasNotApplicableReason(data: Record<string, unknown>): boolean {
    const value = data.not_applicable_reason;
    return typeof value === 'string' && value.trim() !== '';
}

export function asRecord(value: unknown): Record<string, unknown> {
    if (value && typeof value === 'object' && !Array.isArray(value)) {
        return value as Record<string, unknown>;
    }
    return {};
}

export function rowFromResult(meta: ProbeMeta, view: AuditViewReport, t: (key: string) => string): DisplayRow {
    const result = view.results.find((item) => item.probe_id === meta.id);
    const findings = (view.findings ?? []).filter((item) => item.probe === meta.id);
    const probeError = (view.errors ?? []).find((item) => item.probe === meta.id);
    const data = asRecord(result?.data);

    // 优先级与日志明细（log/AuditReportPanel.tsx 的 auditResultState）逐条对齐，先到先得：
    // 执行失败 → 显式不适用 → 真出了正分风险项 → 证据不足标记 → 可判的 ok → 兜底证据不足。
    // 两个视图各写一份判定，顺序一漂就会出现「列表说证据不足、详情说待复核」。

    // 执行失败优先：探针报错/带 error 既不是「不适用」也不是「没查清」，三个口径分开。
    if (probeError || result?.error) {
        return { meta, tone: 'fail', status: '执行未完成', result, findings };
    }
    // 显式不适用：applicable=false / 后端写了不适用原因 / 后端标了 not_applicable 提示 /
    // 差分 calibrated=false。0 分提示照旧带在 findings 里（正文靠 evidencePairs 展开），
    // 只是不标绿、不计待复核；显式的不适用永远优先于分数与家族推断。
    // 唯独「写了原因」只认非空字符串：null / 空串 / 纯空白不是后端声明，
    // 拿它当跳过会把一条真出了正分风险项的观测压成「不适用」。
    const explicitSkip =
        data.applicable === false ||
        hasNotApplicableReason(data) ||
        findings.some((item) => item.status === 'not_applicable') ||
        (isDifferentialResult(result) && data.calibrated === false);
    if (explicitSkip) {
        return { meta, tone: 'skip', status: t('statusNotApplicable'), result, findings, reason: rowReason(data) };
    }
    // 后端真出了计分风险项：这才是复核信号。它比同一条 data 上的证据不足标记更硬：
    // 已经判出问题，就不能因为探针同时盖了「没拿到能下结论的样本」而显示成中性。
    const scored = findings.filter((item) => (item.score ?? 0) > 0);
    if (scored.length > 0) {
        return { meta, tone: 'warn', status: '待复核', result, findings: scored };
    }
    // 证据不足标记：不可分析 / 没拿到用量 / 后端标了 insufficient_evidence。
    if (data.analyzable === false || data.usable === false || data.insufficient_evidence === true) {
        return { meta, tone: 'info', status: t('statusInsufficient'), result, findings, reason: rowReason(data), insufficient: true };
    }
    // 旧差分样本没有 calibrated 键：只能看报告里存下来的家族。非 OpenAI / 没记录 / 元数据
    // 有歧义 ⇒ 这条样本什么都没证明，不能落到下面的 pass（后端重放时也把它踢出分母）。
    if (isDifferentialResult(result) && !differentialCalibrated(data, view)) {
        return {
            meta,
            tone: 'info',
            status: t('statusInsufficient'),
            result,
            findings,
            reason: rowReason(data) ?? 'uncalibrated_family',
            insufficient: true,
        };
    }
    // 仅有 0 分参考项：展示但不进复核（中性，不是证据不足，也不显绿）。
    if (findings.length > 0) {
        return { meta, tone: 'info', status: '仅参考', result, findings };
    }
    if (result?.ok) {
        return { meta, tone: 'pass', status: '未见异常', result, findings };
    }
    // ok=false 但没有 error、也没有任何 finding：这次没拿到结论，不是“执行失败”。
    // 归证据不足（tone=info），不计入 failCount，也不写成“执行未完成”。
        return { meta, tone: 'info', status: t('statusInsufficient'), result, findings, reason: rowReason(data), insufficient: true };
}

export function orderedRows(rows: DisplayRow[]): DisplayRow[] {
    const rank: Record<RowTone, number> = { warn: 0, fail: 1, info: 2, pass: 3, skip: 4 };
    return [...rows].sort((a, b) => rank[a.tone] - rank[b.tone]);
}

export function formatDuration(ms: number): string {
    if (ms < 1000) return `${ms} ms`;
    return `${(ms / 1000).toFixed(1)}s`;
}

export function headline(verdict: AuditVerdict, warnCount: number, failCount: number, insufficientCount: number, t: (key: string, values?: Record<string, string | number>) => string, options: { emptyData?: boolean } = {}): { title: string; sub: string } {
    if (failCount > 0 && warnCount === 0) {
        return { title: '证据不足，部分检查未完成', sub: '未完成的检查不记为异常，只说明这次没查清。' };
    }
    if (verdict === 'unknown') {
        return { title: '证据不足', sub: '跑通的检查太少，不能当成未见异常。' };
    }
    if (warnCount > 0) {
        return {
            title: `发现 ${warnCount} 项需要复核`,
            sub: '其余检查未见异常或仅为结构线索。',
        };
    }
    // 有证据不足项时，不得谎称“未见需要复核项”；不认证真伪。
    if (insufficientCount > 0) {
        return {
            title: t('headlineInsufficientTitle'),
            sub: t('headlineInsufficientSub', { count: insufficientCount }),
            };
    }
    // 报告里没有任何可读明细、也没有存下来的结论：这是「明细读不出来」，
    // 不是「查过没问题」。两者在界面上绝不能长成同一句话。
    if (options.emptyData) {
        return {
            title: '明细不可用',
            sub: '这份报告里没有可读的检查明细，也没有存下来的结论，不能当成未见异常。',
        };
    }
    return {
        title: '未见需要复核的项',
        sub: '这不是原厂证明，只说明这次检查没有待复核线索。',
    };
}

export function evidencePairs(row: DisplayRow): Array<[string, string]> {
    const pairs: Array<[string, string]> = [];
    for (const finding of row.findings) {
        pairs.push(['判定', finding.title]);
        if (finding.recommendation) pairs.push(['建议', finding.recommendation]);
        for (const [key, value] of Object.entries(finding.evidence ?? {})) {
            pairs.push([evidenceKeyLabel(key), evidenceValueText(key, value)]);
        }
    }
    const data = asRecord(row.result?.data);
    for (const [key, value] of Object.entries(data)) {
        if (key === 'applicable') continue;
            pairs.push([evidenceKeyLabel(key), evidenceValueText(key, value)]);
    }
    if (row.result?.error) pairs.push(['错误', sanitizeChannelTestError(row.result.error)]);
    if (pairs.length === 0) pairs.push(['备注', '本次没有可展开的证据字段。']);
    return pairs.slice(0, 16);
}

/**
 * 被动检测开关卡。
 *
 * 摆在检测页而不是设置页，是因为它和主动检测是同一件事的两面，用户需要放在
 * 一起看才能理解差别：主动检测要发请求、烧 token；被动检测只读已经在流的日志，
 * 一分钱不花。参考项目里那些检测工具多多少少都要花钱，这里明确区分开。
 */
/** 窗口小时数 → 人话「近 N 天」。不足一天也按 1 天说。 */
export function windowDays(hours: number | undefined): number {
    if (!hours || hours <= 0) return 7;
    return Math.max(1, Math.round(hours / 24));
}

/**
 * 指纹题目：随机出题（默认）还是固定 36 题。随机题防止中转站认出公开的固定题；
 * 固定题留作对照。只换题目文字，出站形状一模一样。
 */
