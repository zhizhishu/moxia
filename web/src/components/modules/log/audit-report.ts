/**
 * `model_audit_report` 这一列的解析与类型。
 *
 * 单独成模块（而不是留在 AuditReportPanel.tsx 里）的唯一理由：**它要被测试直接加载**。
 * 这一列是 Go 侧 `behavior.ViewReport` 序列化出来的 JSON，前端只是照着读；
 * 两侧字段名一旦对不上，前端不会报错——JSON.parse 照样成功，只是每个字段都是
 * undefined，面板静默变成一片空白。那种失联没有任何编译期或运行期信号，
 * 只有一条对着真实 Go struct 的测试能拦住。
 */

import { isRetiredHighlightKind, isRetiredProbeId } from '../../../lib/audit-retirement';

export interface AuditReportPlain {
    level?: string;
    headline?: string;
    meaning?: string;
    caveat?: string;
    next_step?: string;
}

export interface AuditReportFinding {
    probe?: string;
    severity?: string;
    score?: number;
    title?: string;
    evidence?: Record<string, unknown>;
    recommendation?: string;
    /** Go 侧 ViewFinding.Status（omitempty）：缺省 = 可判，not_applicable = 只作提示。 */
    status?: string;
}

/** 后端 ProbeError 的真实形态是 `{probe, error}` —— 不是 probe_id/message。 */
export interface AuditReportProbeError {
    probe?: string;
    error?: string;
}

/**
 * 后端 ViewResult 的真实形态是 `{probe_id, ok, data, error}` —— 注意是 probe_id，
 * 与 findings/errors 里的 probe 不同名。
 *
 * findings 是「判出来的问题」，是结论；results 是「每个探针测出的原始数」
 * （不管有没有问题都记），是证据。两者不能互替。
 */
export interface AuditReportResult {
    probe_id?: string;
    ok?: boolean;
    data?: Record<string, unknown>;
    error?: string;
}

/** 要点行：日志详情不渲染它，但要在读取时把退役 kind 一并滤掉。 */
export interface AuditReportHighlight {
    kind?: string;
    text?: string;
    tone?: string;
    percent?: number;
}

export interface AuditReport {
    requested_model?: string;
    requested_families?: string[];
    score?: number;
    verdict?: string;
    findings?: AuditReportFinding[];
    results?: AuditReportResult[];
    errors?: AuditReportProbeError[];
    disclaimer?: string;
    plain?: AuditReportPlain;
    family?: string;
    highlights?: AuditReportHighlight[];
}

/**
 * 数组字段的归一：
 * - 字段缺失（undefined）→ 保持缺失：调用方用 `?? []` 兜，不必把「没这个键」
 *   伪装成「有空数组」；
 * - 字段存在但不是数组（脏历史数据可能写成字符串/对象）→ 空数组，
 *   否则渲染端一展开就是 `x.map is not a function`；
 * - 数组里的 null/非对象元素 → 跳掉（它们本来也读不出任何字段）。
 */
function cleanList(value: unknown, isRetired: (item: Record<string, unknown>) => boolean): unknown[] {
    if (!Array.isArray(value)) return [];
    return value.filter(
        (item) => item !== null && typeof item === 'object' && !isRetired(item as Record<string, unknown>)
    );
}

/**
 * 去掉退役探针留下的痕迹：旧报告里这八项的结果、结论和报错一律不再展示。
 *
 * 只改这四个数组：verdict / score / plain / family / disclaimer 原样透传——
 * 历史结论不重算，否则同一份报告会因为前端升级而「改口」。未知/更早的 ID
 * 一律保留（只剔名单里的）。不改入参，返回浅拷贝。
 */
export function dropRetiredProbes(report: AuditReport): AuditReport {
    const next: AuditReport = { ...report };
    if (Object.hasOwn(report, 'findings')) {
        next.findings = cleanList(report.findings, (item) => isRetiredProbeId(item.probe)) as AuditReportFinding[];
    }
    if (Object.hasOwn(report, 'results')) {
        next.results = cleanList(report.results, (item) => isRetiredProbeId(item.probe_id)) as AuditReportResult[];
    }
    if (Object.hasOwn(report, 'errors')) {
        next.errors = cleanList(report.errors, (item) => isRetiredProbeId(item.probe)) as AuditReportProbeError[];
    }
    if (Object.hasOwn(report, 'highlights')) {
        next.highlights = cleanList(report.highlights, (item) => isRetiredHighlightKind(item.kind)) as AuditReportHighlight[];
    }
    return next;
}

/**
 * 把这一列解析成报告；没被检测过或数据坏了都返回 null。
 *
 * 为什么要吞掉解析异常而不是抛出：这一列是历史数据，库里可能存着旧版本写下的、
 * 或人工改坏的 JSON。为了一条读不懂的历史记录，让整个日志详情弹窗白屏——
 * 那等于用一条陈年脏数据惩罚用户查当前问题。
 * 返回 null = "这行没有可展示的检测明细"，其余详情照常显示。
 */
export function parseAuditReport(raw?: string | null): AuditReport | null {
    const text = raw?.trim();
    if (!text) return null;
    try {
        const parsed: unknown = JSON.parse(text);
        // 数组和 null 都是合法 JSON 但不是报告；放过去会在渲染时炸。
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
        return dropRetiredProbes(parsed as AuditReport);
    } catch {
        return null;
    }
}
