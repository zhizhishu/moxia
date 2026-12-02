/** Shared evidence wording; unknown keys/reasons remain visible rather than disappearing. */
export const EVIDENCE_KEY_LABELS: Record<string, string> = {
    method: '比对方式',
    repeats: '重复词数',
    base_prompt_tokens: '基准请求输入用量',
    long_prompt_tokens: '加长请求输入用量',
    delta: '实测用量差',
    expected_delta: '标定用量差',
    expected_by_encoding: '各编码的标定值',
    delta_is_golden: '差值符合标定',
    calibrated: '已标定',
    usage_usable: '用量可用',
    usable: '可判样本',
    applicable: '适用',
    not_applicable_reason: '不适用原因',
    reason: '原因',
    insufficient_evidence: '证据不足',
    truncated: '输出被截断',
    finish_reason: '结束原因',
    expected: '期望回显',
    actual: '实际回显',
};

export function evidenceKeyLabel(key: string): string {
    return EVIDENCE_KEY_LABELS[key] ?? key;
}

export const PROBE_REASON_LABELS: Record<string, string> = {
    uncalibrated_family: '模型家族未标定，这项不参与判定',
    no_calibrated_profile: '没有可比的标定样本',
};

export function probeReasonLabel(reason: unknown): string {
    if (typeof reason !== 'string') return '';
    const value = reason.trim();
    if (value === '') return '';
    return PROBE_REASON_LABELS[value] ?? value;
}

export function evidenceValueText(key: string, value: unknown): string {
    if (value === null || value === undefined) return '—';
    if (typeof value === 'boolean') return value ? '是' : '否';
    if (typeof value === 'string') {
        return key === 'reason' || key === 'not_applicable_reason' ? probeReasonLabel(value) : value;
    }
    if (typeof value === 'number') return String(value);
    try {
        return JSON.stringify(value);
    } catch {
        return String(value);
    }
}
