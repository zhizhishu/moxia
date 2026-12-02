'use client';

import { useMemo } from 'react';
import { highlightRows, provenanceView } from '@/lib/audit-highlights';
import { stripRetiredProbes } from './v6';
import { hlwyComparabilityLabel, hlwyExecutionLabel, readHlwyComparison } from './hlwy';

import { PROBES, KNOWN_VERDICTS, rowFromResult, orderedRows, headline } from './page-model';

import { readFingerprint } from './fingerprint';
import type { useAuditPageState } from './use-audit-page-state';
export function useAuditReportView(state: ReturnType<typeof useAuditPageState>) {
    const { t, report, recompare } = state;
    // 旧报告里可能还有已退役的探针：渲染前统一过滤，页面只读这份视图（不改原报告、不重算结论）。
    const auditView = useMemo(() => (report ? stripRetiredProbes(report.report) : null), [report]);
    const rows = useMemo(() => {
        if (!auditView) return [];
        const ran = new Set(auditView.results.map((item) => item.probe_id));
        return orderedRows(
            PROBES.filter((meta) => ran.has(meta.id)).map((meta) => rowFromResult(meta, auditView, t)),
        );
    }, [auditView, t]);
    // 指纹结论单独读出来：它是唯一能认出模型的内容，不能只当一行状态显示。
    // 必须读过滤后的视图：原始 report.results 可能混着 null/脏元素，
    // readFingerprint 一碰 item.probe_id 就是整页白屏。
    const fingerprint = useMemo(() => readFingerprint(auditView), [auditView]);
    // 要点行与渠道来源卡都只读后端算好的结论（百分比不自己算、线索不自己判）。
    // 要点行也走过滤视图：旧报告里退役项的 kind（分词器/系统提示/签名）一并丢掉。
    const highlights = useMemo(() => highlightRows(auditView), [auditView]);
    const provenance = useMemo(() => provenanceView(auditView), [auditView]);
    // 复核数只计 Score>0；参考项（tone=info）永不进「需要复核」。
    const warnCount = auditView ? (auditView.findings ?? []).filter((f) => (f.score ?? 0) > 0).length : 0;
    const failCount = rows.filter((row) => row.tone === 'fail').length;
    const insufficientCount = rows.filter((row) => row.insufficient).length;
    const hlwyView = useMemo(() => readHlwyComparison(report?.report), [report]);
    // 换基准重算的视图优先展示，但它只活在内存里。
    const recompareView = useMemo(() => readHlwyComparison(recompare?.report), [recompare]);
    const activeView = recompareView ?? hlwyView;
    // 「空数据」= 没有结果、没有发现、也没有报错。旧库里有这种只剩外壳的报告。
    const emptyReportData =
        !!auditView &&
        auditView.results.length === 0 &&
        (auditView.findings ?? []).length === 0 &&
        (auditView.errors ?? []).length === 0;
    // 存下来的结论 = 后端写的风险档位（或 plain 里的 headline，那是另一条分支）。
    // 都没有时就是「读不出来」，不能落到「未见需要复核的项」。
    const noStoredConclusion = !KNOWN_VERDICTS.includes(String(report?.report.verdict ?? ''));
    // 存下来的 headline 只读不改：有效原话照原样展示（下面算出的中性说明也另起一句，不重写它）。
    // 但只有**非空字符串**才算存下来的结论：null / 空串 / 纯空白都不是——
    // 拿空白串当标题只会在页顶留一片空白，还把该说的「明细不可用」挤掉。
    const storedPlain = !activeView ? report?.report.plain : undefined;
    const storedHeadlineText = storedPlain && typeof storedPlain.headline === 'string' ? storedPlain.headline : '';
    const hasStoredHeadline = storedHeadlineText.trim() !== '';
    const copy = activeView
        ? {
            title: activeView.headline || hlwyExecutionLabel(activeView.execution),
            sub: activeView.summary || hlwyComparabilityLabel(activeView.comparability),
        }
        : report
        ? (hasStoredHeadline
            ? { title: storedHeadlineText, sub: storedPlain?.meaning || storedPlain?.summary || '' }
            : headline(report.report.verdict, warnCount, failCount, insufficientCount, t, {
                  emptyData: emptyReportData && noStoredConclusion,
              }))
        : null;

    return { auditView, rows, fingerprint, highlights, provenance, warnCount, failCount, insufficientCount, hlwyView, recompareView, activeView, emptyReportData, noStoredConclusion, storedPlain, storedHeadlineText, hasStoredHeadline, copy };
}
