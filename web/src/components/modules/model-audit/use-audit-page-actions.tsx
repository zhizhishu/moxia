'use client';

import { useEffect, useRef } from 'react';
import { type AuditProbeId, type AuditResult, type AuditViewReport } from '@/api/endpoints/model-audit';
import { toast } from '@/components/common/Toast';
import { isDriftReport } from './drift-model';
import { ACTIVE_PROBE_IDS, isActiveProbe, type AuditPreset,
} from './v6';
import { downloadJson, hlwyExportFull, hlwyExportLegacy, hlwySaveEligibility, readStoredReport,
} from './hlwy';


import type { useAuditPageState } from './use-audit-page-state';
import type { useAuditReportView } from './use-audit-report-view';
type ViewState = ReturnType<typeof useAuditPageState> & ReturnType<typeof useAuditReportView>;

export function useAuditPageActions(state: ViewState) {
    const { enqueueAudit, setTab, setChannelId, setModelNames, setPreset, setSelected, setPageState, report, setReport, setHlwyChecked, setHlwyBaselineId, hlwySamples, setHlwySamples, setHlwyPanelOpen, setRerunChannelId, setRecompare, background, setFocusJobId, setSubmitting, reportResultIdRef, channel, targetModels, hlwyOn, enqueueHlwy, recompareHlwy, saveHlwyBaseline, selectedBaselineFor, hlwyPlan, hlwyStart, probeGroups, nothingToRun, activeView } = state;
    const driftSubmitLock = useRef(false);
    const chooseChannel = (id: number) => {
        setChannelId(id);
        // 用户自己重新选了渠道：上一条「原来的渠道不见了」的提醒就失效了。
        setRerunChannelId(null);
        setModelNames([]);
    };
    const choosePreset = (next: AuditPreset) => {
        setPreset(next);
    };
    const toggleProbes = (ids: readonly AuditProbeId[], checked: boolean) => {
        setPreset('custom');
        setSelected((current) => {
            if (checked) return ACTIVE_PROBE_IDS.filter((item) => ids.includes(item) || current.includes(item));
            return current.filter((item) => !ids.includes(item));
        });
    };

    // 唯一的提交入口：把选中的模型交给**后端真队列**，然后立刻返回。
    //
    // 多探针检测：同一套检查的模型合成一单（Claude 和非 Claude 的签名项不同，分开交）。
    // 数字习惯：一个模型一单（后端要求），基准按「自动」或手动选的那份。
    // 不管点一个还是一批，都可以关页面、隔天回来在「任务」里看。
    const submitAll = async () => {
        if (!channel) return;
        const names = targetModels;
        if (names.length === 0) {
            toast.warning('先选要检测的模型');
            return;
        }
        if (state.driftOn) {
            if (driftSubmitLock.current || state.startDisabled || names.length !== 1 || !state.driftPlan?.enabled) return;
            driftSubmitLock.current = true;
            setSubmitting(true);
            try {
                const res = await state.enqueueDrift.mutateAsync({
                    channel_id: channel.id, kind: 'drift_check', models: [names[0]],
                    drift: { suite_id: state.driftPlan.suite_id, repeats: state.driftRepeats, want_logprobs: state.wantLogprobs },
                });
                state.setStoredDrift(null);
                setReport(null);
                setRecompare(null);
                setPageState('idle');
                setFocusJobId(res.job_id);
                if (!background) setTab('tasks');
                toast.success(state.t('driftPage.enqueued', { id: res.job_id }));
            } catch (error) {
                toast.error(error instanceof Error ? error.message : state.t('driftPage.submitFailed'));
            } finally {
                driftSubmitLock.current = false;
                setSubmitting(false);
            }
            return;
        }
        if (nothingToRun) {
            toast.warning('这个模型没有可用的检查项');
            return;
        }
        if (hlwyOn && hlwyStart.disabled) {
            toast.warning(hlwyStart.reason || '数字习惯现在还不能提交');
            return;
        }
        const hlwyRuns = hlwyOn
            ? names.map((name) => ({ name, baselineId: selectedBaselineFor(name) }))
            : [];
        if (hlwyRuns.some((run) => !run.baselineId)) {
            toast.warning(state.t('wave1.chooseBaseline'));
            return;
        }
        setSubmitting(true);
        const jobIds: number[] = [];
        const errors: string[] = [];
        try {
            for (const group of probeGroups) {
                // 显式白名单：退役项一律不发；筛完为空就整组不发（不产生空 probes 的单）。
                const probes = group.probes.filter((id) => isActiveProbe(id));
                if (probes.length === 0) continue;
                try {
                    const res = await enqueueAudit.mutateAsync({ channel_id: channel.id, models: group.models, probes });
                    jobIds.push(res.job_id);
                } catch (error) {
                    errors.push(error instanceof Error ? error.message : '提交失败');
                }
            }
            for (const run of hlwyRuns) {
                try {
                    const res = await enqueueHlwy.mutateAsync({
                        channel_id: channel.id,
                        models: [run.name] as [string],
                        kind: 'hlwy_compare',
                        hlwy: {
                            samples: hlwySamples,
                            baseline_id: run.baselineId,
                            protocol_id: hlwyPlan?.protocol_id ?? '',
                        },
    });
                    jobIds.push(res.job_id);
                } catch (error) {
                    errors.push(`数字习惯 · ${run.name}：${error instanceof Error ? error.message : '提交失败'}`);
                }
            }
        } finally {
            setSubmitting(false);
        }
        if (jobIds.length > 0) {
            state.setStoredDrift(null);
            // 提交成功就丢掉上一轮的报告：不清的话，用户可能把上一轮结论当成「这次的报告」导出。
            setReport(null);
            setRecompare(null);
            setPageState('idle');
            toast.success(
                `已提交 ${names.length} 个模型，后台开始检测（任务 ${jobIds.map((id) => `#${id}`).join('、')}）`,
            );
            if (!background) setTab('tasks');
        }
        if (errors.length > 0) toast.error(errors.join('；'));
    };

    // 再跑一轮数字习惯：把上一轮的渠道、型号、基准、样本量全部填回去，然后**回到提交页**。
    // 不直接入队：再跑一轮会真的再花一次钱，必须让用户自己按下那个按钮。
    const rerunHlwy = () => {
        if (!activeView) return;
        if (report?.channel_id) {
            state.setChannelFilter('all');
            setChannelId(report.channel_id);
            setRerunChannelId(report.channel_id);
        }
        const rerunModel = report?.model || report?.upstream_model || '';
        if (rerunModel) setModelNames([rerunModel]);
        if (activeView.chosenBaselineId) setHlwyBaselineId(activeView.chosenBaselineId);
        const planned = activeView.counts?.planned_calls;
        if (planned === 100 || planned === 200) setHlwySamples(planned);
        // 只重跑数字习惯：其他检查项先都不勾，免得顺手多花一单。
        setPreset('custom');
        setSelected([]);
        setHlwyChecked(true);
        setHlwyPanelOpen(true);
        setTab('test');
        setPageState('idle');
        setReport(null);
        setRecompare(null);
        toast.success('参数已按上一轮填好，再点一次「开始检测」才会真的发请求');
    };

    // 把这次结果存成基准。前端只做一次粗筛，服务端还会独立再校验一遍。
    const saveHlwyResult = () => {
        if (!report || !activeView) return;
        if (!hlwySaveCheck.eligible) {
            toast.warning(hlwySaveCheck.reason);
            return;
        }
        const resultId = report.result_id;
        if (typeof resultId !== 'number' || !Number.isInteger(resultId) || resultId <= 0) {
            toast.warning('这条结果没有可用的编号，存不成基准（请从「任务」的记录里重新打开它）');
            return;
        }
        const label = `${report.model || report.upstream_model || '模型'} · 自采`;
        saveHlwyBaseline.mutate(
            { result_id: resultId, label },
            {
                onSuccess: (data) => {
                    toast.success(`已存成基准：${data.baseline.label}`);
                    setHlwyBaselineId(data.baseline.id);
                },
                onError: (error) =>
                    toast.error('存成基准失败', {
                description: error instanceof Error ? error.message : String(error),
            }),
            },
        );
    };

    // 换一份基准重算：离线，不发请求、不写库、不改原报告。
    const recompareWith = (baselineId: string) => {
        const resultId = report?.result_id;
        if (typeof resultId !== 'number' || !Number.isInteger(resultId) || resultId <= 0) {
            toast.warning('要从「任务」的记录里打开这条结果才能重算');
            return;
        }
        // 旧请求的响应不能盖到新报告上。
        const stillCurrent = () => reportResultIdRef.current === resultId;
        recompareHlwy.mutate(
            { result_id: resultId, baseline_id: baselineId },
            {
                onSuccess: (data) => {
                    if (!stillCurrent()) return;
                    setRecompare({ baselineId, report: data.report });
                },
                onError: (error) => {
                    if (!stillCurrent()) return;
                    toast.error('重算失败', {
                description: error instanceof Error ? error.message : String(error),
            });
                },
    },
        );
    };

    useEffect(() => {
        reportResultIdRef.current = report?.result_id ?? null;
    }, [report]);

    const exportHlwyFull = () => {
        if (!report) return;
        const payload = hlwyExportFull(report.report);
        if (!payload) {
            toast.error('这份报告里没有对照细节，导不出来');
            return;
        }
        downloadJson(`hlwy-compare-${report.result_id ?? 'report'}.json`, payload);
    };

    const exportHlwyLegacy = () => {
        if (!report) return;
        const payload = hlwyExportLegacy(activeView, {
            model: report.model || report.upstream_model,
            timestamp: report.finished_at,
        });
        if (!payload) {
            toast.error('没有原始数字，导不出旧格式');
            return;
        }
        downloadJson(`hlwy-${report.result_id ?? 'report'}-legacy.json`, payload);
    };
    const hlwySaveCheck = hlwySaveEligibility(activeView, {
        resultId: report?.result_id,
        resultStatus: report?.result_status,
    });

    // 再测一轮：只重跑指纹这一项，同一渠道、同一型号；题目由后端重新随机生成。
    const retestFingerprint = async () => {
        if (!report) return;
        const model = report.model || report.upstream_model;
        if (!model) return;
        try {
            const res = await enqueueAudit.mutateAsync({
                channel_id: report.channel_id,
                models: [model],
                probes: ['fingerprint'],
            });
            toast.success(`已提交再测一轮（任务 #${res.job_id}），结果在「任务」里看`);
            setReport(null);
            setPageState('idle');
            setTab('tasks');
        } catch (error) {
            toast.error(error instanceof Error ? error.message : '提交失败');
        }
    };

    // 把记录里存好的报告重新摊到「检测」页右边。报告以结果行的 report 字段为准，点开时现解析；
    // 解析失败要明确报错，不能静默显示空报告（空报告会被读成「查过没问题」）。
    const openStoredReport = (result: AuditResult) => {
        // Stored drift reports have a distinct schema, not the multi-probe `results` array.
        let raw: unknown;
        try { raw = JSON.parse(result.report); } catch { /* legacy reader provides the error below */ }
        if (isDriftReport(raw)) {
            setReport(null);
            setRecompare(null);
            state.setStoredDrift({ id: result.id, report: raw });
            setTab('test');
            setPageState('report');
            return;
        }
        const read = readStoredReport(result.report || '');
        if (!read.ok) {
            toast.error(read.error);
            return;
        }
        state.setStoredDrift(null);
        const view = read.view as unknown as AuditViewReport;
        setReport({
            result_id: result.id,
            channel_id: result.channel_id,
            channel_name: result.channel_name,
            upstream_model: result.upstream_model,
            endpoint: '',
            duration_ms: result.duration_ms,
            report: view,
            finished_at: result.finished_at,
            model: result.model,
            result_status: result.status,
        });
        setRecompare(null);
        // 「完整报告」切回检测页右边。
        setTab('test');
        setPageState('report');
    };

    const exportJson = () => {
        if (!report) return;
        // 导出的是原报告：页面渲染才过滤退役探针，导出保留历史原样。
        const blob = new Blob([JSON.stringify(report, null, 2)], { type: 'application/json' });
            const url = URL.createObjectURL(blob);
        const link = document.createElement('a');
        link.href = url;
        link.download = `model-audit-${report.channel_id}.json`;
        link.click();
        URL.revokeObjectURL(url);
    };
    const openRecentReport = (jobId: number) => {
        setFocusJobId(jobId);
        setTab('tasks');
    };

    return { chooseChannel, choosePreset, toggleProbes, submitAll, rerunHlwy, saveHlwyResult, recompareWith, exportHlwyFull, exportHlwyLegacy, hlwySaveCheck, retestFingerprint, openStoredReport, exportJson, openRecentReport };
}
