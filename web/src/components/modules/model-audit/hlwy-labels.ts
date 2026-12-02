import type { HlwyConditions } from '@/api/endpoints/model-audit';
import { numOrNull, strOrEmpty, boolOrNull, strArray } from './hlwy-primitives';
export function hlwySourceLabel(sourceKind: string): string {
    switch (sourceKind) {
        case 'builtin_hlwy':
            return 'hlwy 社区基准';
        case 'imported_hlwy':
            return '导入的旧文件';
        case 'local_capture':
            return '本地自采';
        default:
            return sourceKind ? `来源未识别（${sourceKind}）` : '来源未标注';
    }
}

export function hlwyExecutionLabel(execution: string): string {
    switch (execution) {
        case 'sampling':
            return '采样中';
        case 'complete':
            return '对照完成';
        case 'canceled':
            return '已停止，保留已有结果';
        case 'timed_out':
            return '超时结束，保留已有结果';
        case 'failed':
            return '失败';
        case 'interrupted':
            return '执行中断，保留已有结果';
        default:
            return '状态未知';
    }
}

/** 仅翻译本项目已有的停止原因；原始码仍由完整导出保留。 */
export function hlwyStopReasonLabel(code: string): string {
    if (!code) return '';
    const labels: Record<string, string> = {
        canceled: '已取消采样',
        interrupted: '采样意外中断',
        run_timeout: '采样时间已到，提前结束',
        consecutive_failures: '连续多次调用失败，已停止采样',
        reserve_failed: '无法登记下一次调用，已停止采样',
        settle_failed: '无法保存本次回答，已停止采样',
        prompt_mismatch: '采样题目发生变化，已停止采样',
        protocol_mismatch: '采样方法不一致，已停止采样',
        conditions_changed: '采样设置发生变化，已停止采样',
        request_rejected: '请求未被接受，已停止采样',
        compare_failed: '未能完成比较，已保留采样结果',
        temperature_changed: '随机性设置发生变化，已停止采样',
        top_p_changed: '选词范围设置发生变化，已停止采样',
        stream_changed: '回复方式发生变化，已停止采样',
        max_tokens_changed: '回复长度上限发生变化，已停止采样',
        thinking_changed: '思考设置发生变化，已停止采样',
        reasoning_effort_changed: '思考强度发生变化，已停止采样',
        system_changed: '系统提示发生变化，已停止采样',
        tools_changed: '工具设置发生变化，已停止采样',
        http_401: '渠道认证失败，已停止采样',
        http_403: '渠道拒绝访问，已停止采样',
        http_404: '请求的模型或接口不可用，已停止采样',
        http_429: '调用过于频繁或额度受限，已停止采样',
    };
    return labels[code] || (/^http_4\d{2}$/.test(code)
        ? '请求未被接受，已停止采样'
        : '采样未能继续，具体原因未记录');
}

export function hlwyComparabilityLabel(comparability: string): string {
    switch (comparability) {
        case 'matched':
            return '两边采样条件一致';
        case 'different':
            return '两边采样条件不同，分布只能作参考';
        case 'unknown':
            return '采样条件没有完整记录';
        case 'incompatible':
            return '协议或题目不兼容，不能放在一起比';
        default:
            return '可比性未标注';
    }
}

export function hlwyComparabilityTone(comparability: string): 'ok' | 'warn' | 'ref' {
    switch (comparability) {
        case 'matched':
            return 'ok';
        case 'different':
            return 'warn';
        default:
            return 'ref';
    }
}

/** 采样条件逐项文案；缺的写「未知」，绝不拿默认值代替。 */
export function hlwyConditionRows(conditions: Record<string, unknown> | null): { label: string; value: string }[] {
    if (!conditions) {
        return [{ label: '采样条件', value: '未知（报告里没有记录）' }];
    }
    const typed = conditions as HlwyConditions;
    const triState = (state: unknown, value: unknown): string => {
        if (state === 'absent') return '未下发（观测到省略）';
        if (state === 'unknown' || state === undefined) return '未知';
        const n = numOrNull(value);
        return n === null ? '未知' : String(n);
    };
    const boolText = (value: unknown): string => {
        const b = boolOrNull(value);
        return b === null ? '未知' : b ? '是' : '否';
    };
    const rows: { label: string; value: string }[] = [
        // 「接口协议」和「题目协议」分开写：前者是请求走的协议族（openai-chat /
        // anthropic-messages），后者是题目与解析的版本（hlwy-number355-v1）。
        // 合成一行「协议」就会让人把方法版本当成请求协议读。
        { label: '接口协议', value: strOrEmpty(typed.protocol) || '未知' },
        { label: '题目协议', value: strOrEmpty(typed.protocol_id) || '未知' },
        { label: '解析版本', value: strOrEmpty(typed.parser_version) || '未知' },
        {
            label: '题目指纹',
            value: strOrEmpty(typed.prompt_sha256) ? strOrEmpty(typed.prompt_sha256).slice(0, 12) : '未知',
        },
        { label: '传输形态', value: strOrEmpty(typed.transport_profile) || '未知' },
        { label: 'temperature', value: triState(typed.temperature_state, typed.temperature) },
        { label: 'top_p', value: triState(typed.top_p_state, typed.top_p) },
        {
            label: 'max_tokens',
            value:
                numOrNull(typed.max_tokens) === null
                    ? '未知'
                    : `${strOrEmpty(typed.max_token_field) || 'max_tokens'}=${typed.max_tokens}`,
        },
        { label: 'stream', value: boolText(typed.stream) },
        { label: 'thinking', value: strOrEmpty(typed.thinking) || '未知' },
        { label: 'reasoning_effort', value: strOrEmpty(typed.reasoning_effort) || '未知' },
        { label: '注入 system', value: boolText(typed.system_injected) },
        { label: '注入 tools', value: boolText(typed.tools_injected) },
        { label: '条件完整度', value: strOrEmpty(typed.completeness) || '未知' },
    ];
    const unknownFields = strArray(typed.unknown_fields);
    if (unknownFields.length > 0) {
        rows.push({ label: '未记录字段', value: unknownFields.join('、') });
    }
    return rows;
}

/** 条件对照里一行的一致性判定。 */
export type HlwyConditionCompareRow = {
    label: string;
    run: string;
    baseline: string;
    /** same=两边都记了且相同；differs=两边都记了但不同；unknown=至少一边没记录。 */
    state: 'same' | 'differs' | 'unknown';
};
const CONDITION_UNKNOWN_TEXT = '未知';
const CONDITION_ABSENT_TEXT = '未下发（观测到省略）';

/**
 * 本渠道与基准的采样条件逐项对照。
 *
 * 只拿「两边都记了」的值判相同/不同；有一边是「未知」就写 unknown，不能说
 * 一致，更不能拿默认值补齐再比。基准没记录条件时返回空数组，由界面直说。
 */
export function hlwyConditionCompareRows(
    run: Record<string, unknown> | null,
    baseline: Record<string, unknown> | null
): HlwyConditionCompareRow[] {
    if (!run || !baseline) return [];
    const baseRows = new Map(hlwyConditionRows(baseline).map((row) => [row.label, row.value]));
    return hlwyConditionRows(run).map((row) => {
        const base = baseRows.get(row.label) ?? CONDITION_UNKNOWN_TEXT;
        const known = (text: string) => text !== CONDITION_UNKNOWN_TEXT && !text.startsWith('未知');
        let state: HlwyConditionCompareRow['state'] = 'unknown';
        if (known(row.value) && known(base)) {
            state = row.value === base ? 'same' : 'differs';
        }
        // 「未下发」和「未知」不是同一件事，两者对比一律当未知，不当成相同。
        if (row.value === CONDITION_ABSENT_TEXT || base === CONDITION_ABSENT_TEXT) {
            if (row.value !== base) state = 'unknown';
        }
        return { label: row.label, run: row.value, baseline: base, state };
    });
}

/** 一条原因码的人话说明；severity 用来选颜色。 */
export type HlwyReasonMessage = {
    code: string;
    text: string;
    severity: 'incompatible' | 'differs' | 'unknown' | 'other';
};

/**
 * 原因码 → 人话。
 *
 * 这份表对应后端 `HlwyComparability` 发出的枚举（不可对照 / 有差异 / 不知道）。
 * 认不出的码不猜意思，也不把机器串当解释摆给用户看：直接说本地没有这条说明。
 */
const HLWY_REASON_TEXT: Record<string, { text: string; severity: HlwyReasonMessage['severity'] }> = {
    protocol_mismatch: { text: '两边题目协议不同，分布不能放在一起比', severity: 'incompatible' },
    parser_mismatch: { text: '两边解析版本不同，抽出来的数字口径不一样', severity: 'incompatible' },
    prompt_mismatch: { text: '两边问的题目不同（指纹对不上），不能放在一起比', severity: 'incompatible' },
    api_protocol_differs: { text: '两边请求走的接口协议不同（仍可对照，但要留痕）', severity: 'differs' },
    temperature_differs: { text: '两边 temperature 不同', severity: 'differs' },
    top_p_differs: { text: '两边 top_p 不同', severity: 'differs' },
    stream_differs: { text: '一边流式一边非流式', severity: 'differs' },
    max_tokens_differs: { text: '两边输出长度上限不同', severity: 'differs' },
    thinking_differs: { text: '两边 thinking 设置不同', severity: 'differs' },
    reasoning_effort_differs: { text: '两边 reasoning_effort 不同', severity: 'differs' },
    system_differs: { text: '一边注入了 system，一边没有', severity: 'differs' },
    tools_differs: { text: '一边注入了 tools，一边没有', severity: 'differs' },
    transport_differs: { text: '两边传输形态不同（裸客户端 / 中转链）', severity: 'differs' },
    api_protocol_unknown: { text: '接口协议至少一边没记录', severity: 'unknown' },
    protocol_unknown: { text: '题目协议至少一边没记录', severity: 'unknown' },
    parser_unknown: { text: '解析版本至少一边没记录', severity: 'unknown' },
    prompt_unknown: { text: '题目指纹至少一边没记录', severity: 'unknown' },
    temperature_unknown: { text: 'temperature 至少一边没记录', severity: 'unknown' },
    top_p_unknown: { text: 'top_p 至少一边没记录', severity: 'unknown' },
    stream_unknown: { text: 'stream 至少一边没记录', severity: 'unknown' },
    max_tokens_unknown: { text: '输出长度上限至少一边没记录', severity: 'unknown' },
    thinking_unknown: { text: 'thinking 至少一边没记录', severity: 'unknown' },
    reasoning_effort_unknown: { text: 'reasoning_effort 至少一边没记录', severity: 'unknown' },
    system_unknown: { text: '是否注入 system 至少一边没记录', severity: 'unknown' },
    tools_unknown: { text: '是否注入 tools 至少一边没记录', severity: 'unknown' },
    transport_unknown: { text: '传输形态至少一边没记录', severity: 'unknown' },
    conditions_incomplete: { text: '至少一边的采样条件没记全', severity: 'unknown' },
    };

export function hlwyReasonMessages(codes: string[]): HlwyReasonMessage[] {
    const out: HlwyReasonMessage[] = [];
    for (const code of codes) {
        const known = HLWY_REASON_TEXT[code];
        if (known) {
            out.push({ code, text: known.text, severity: known.severity });
            continue;
        }
        out.push({ code, text: '本地还没有这条原因的说明，以服务端记录为准', severity: 'other' });
    }
    return out;
}

/* ------------------------------------------------------------------ *
 * 分箱
 * ------------------------------------------------------------------ */

/** 把 355 项分布压成 36 段占比；输入不合法时返回空数组。 */
