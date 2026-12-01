const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

const { describeProbeEvidence } = load('src/components/modules/log/probe-evidence.ts');

test('把 token 加减法的证据翻成中文名，并给出可复算的式子', () => {
    const rows = describeProbeEvidence('token_arithmetic', {
        input: 1200,
        output: 300,
        sum: 1500,
        total: 1700,
        diff: 200,
    });

    assert.deepEqual(
        rows.map((r) => r.label),
        ['输入 token', '输出 token', '输入 + 输出', '日志记的总数', '差额']
    );

    // 数字必须原样露出，不加工、不加千分位——用户是来核对的。
    assert.equal(rows.find((r) => r.label === '日志记的总数').value, '1700');

    // 关键的两行要能自己算出来。
    assert.equal(rows.find((r) => r.label === '输入 + 输出').formula, '1200 + 300 = 1500');
    assert.equal(rows.find((r) => r.label === '差额').formula, '1700 - 1500 = 200');
});

test('缓存超输入的证据同样给得出加法式子', () => {
    const rows = describeProbeEvidence('cache_exceeds_prompt', {
        cache_hit: 1500,
        cache_write: 400,
        cache_total: 1900,
        input_tokens: 1200,
    });

    assert.equal(rows.find((r) => r.label === '缓存合计').formula, '1500 + 400 = 1900');
    assert.equal(rows.find((r) => r.label === '输入 token').value, '1200');
});

test('字符/token 比值给的是除法式子，不是把 ratio 原样抄一遍', () => {
    const rows = describeProbeEvidence('char_token_ratio', {
        chars: 900,
        output_tokens: 100,
        ratio: 9,
        min: 1.2,
        max: 10,
    });

    assert.equal(rows.find((r) => r.label === '字符 / token').formula, '900 / 100 = 9.00');
});

test('分母是 0 时不编式子，宁可只给数字', () => {
    const rows = describeProbeEvidence('char_token_ratio', {
        chars: 900,
        output_tokens: 0,
        ratio: 0,
    });

    const ratioRow = rows.find((r) => r.label === '字符 / token');
    assert.equal(ratioRow.formula, undefined);
    assert.equal(ratioRow.value, '0');
});

test('扣过推理时：比值用净字符除以可见输出，不是日志里的输出总量', () => {
    // 72 已扣掉 12 个推理字符（落库的 chars 就是净数），分母只有 4 个可见 token。
    const rows = describeProbeEvidence('char_token_ratio', {
        chars: 72,
        output_tokens: 16,
        ratio: 18,
        min: 1.2,
        max: 10,
        counted_parts: ['content'],
        reasoning_tokens: 12,
        visible_output_tokens: 4,
        reasoning_chars_excluded: 12,
    });

    assert.equal(rows.find((r) => r.label === '字符 / token').formula, '72 / 4 = 18.00');
    assert.equal(rows.find((r) => r.label === '可见输出 token').value, '4');
    assert.equal(rows.find((r) => r.label === '推理 token').value, '12');
    assert.equal(rows.find((r) => r.label === '已扣推理字符数').value, '12');
});

test('旧数据没有 visible_output_tokens 时退回 output_tokens 做分母', () => {
    const rows = describeProbeEvidence('char_token_ratio', {
        chars: 900,
        output_tokens: 100,
        ratio: 9,
    });

    assert.equal(rows.find((r) => r.label === '字符 / token').formula, '900 / 100 = 9.00');
});

test('可见输出为 0 时不拿 output_tokens 冒充分母，也不编式子', () => {
    const rows = describeProbeEvidence('char_token_ratio', {
        chars: 72,
        output_tokens: 16,
        ratio: 0,
        reasoning_tokens: 16,
        visible_output_tokens: 0,
    });

    assert.equal(rows.find((r) => r.label === '字符 / token').formula, undefined);
});

// 分母只看「visible_output_tokens 这个键在不在」：键在就用它，不可用就不给式子；
// 键不在（旧数据）才退回 output_tokens。两件事以前被 ?? 混成了一件。
test('visible_output_tokens 键在但不可用时，不拿 output_tokens 顶替分母', () => {
    for (const bad of [null, undefined, 'n/a', -4, 0]) {
        const rows = describeProbeEvidence('char_token_ratio', {
            chars: 72,
            output_tokens: 16,
            ratio: 0,
            visible_output_tokens: bad,
        });
        assert.equal(
            rows.find((r) => r.label === '字符 / token').formula,
            undefined,
            `visible_output_tokens=${String(bad)} 不该除出式子（output_tokens 是另一个口径）`,
        );
    }
});

test('选中的分母不是正数就不编式子（两个口径都算）', () => {
    // 有这一栏：负数不行。
    const visibleNegative = describeProbeEvidence('char_token_ratio', { chars: 72, output_tokens: 16, ratio: 0, visible_output_tokens: -4 });
    assert.equal(visibleNegative.find((r) => r.label === '字符 / token').formula, undefined);
    // 没这一栏：退回的 output_tokens 同样得是正数。
    const outputNegative = describeProbeEvidence('char_token_ratio', { chars: 72, output_tokens: -16, ratio: 0 });
    assert.equal(outputNegative.find((r) => r.label === '字符 / token').formula, undefined);
    const outputZero = describeProbeEvidence('char_token_ratio', { chars: 0, output_tokens: 0, ratio: 0 });
    assert.equal(outputZero.find((r) => r.label === '字符 / token').formula, undefined);
});

test('扣过推理的证据顺序：分母来源排在比值前面，阈值仍垫底', () => {
    const rows = describeProbeEvidence('char_token_ratio', {
        ratio: 18,
        visible_output_tokens: 4,
        reasoning_chars_excluded: 12,
        out_of_order_extra: 1,
        reasoning_tokens: 12,
        max: 10,
        min: 1.2,
        output_tokens: 16,
        chars: 72,
    });

    assert.deepEqual(
        rows.map((r) => r.label),
        [
            '正文字符数',
            '输出 token',
            '推理 token',
            '可见输出 token',
            '已扣推理字符数',
            '字符 / token',
            '合理下限',
            '合理上限',
            // 认不出的键依然原样垫在最后。
            'out_of_order_extra',
        ]
    );
});

test('跳过核对时：三种已知原因翻成人话，原因排在最后一行', () => {
    const cases = {
        no_visible_text: '没有可数正文',
        reasoning_detail_missing: '上游未给思考明细（报文缺 reasoning_tokens）',
        reasoning_detail_not_subtractable: '思考明细扣不出可见 token',
    };
    for (const [code, human] of Object.entries(cases)) {
        const rows = describeProbeEvidence('char_token_ratio_unavailable', {
            skip_reason: code,
            max: 10,
            min: 1.2,
            ratio: 0,
            output_tokens: 0,
            chars: 0,
        });

        assert.deepEqual(
            rows.map((r) => r.label),
            ['正文字符数', '输出 token', '字符 / token', '合理下限', '合理上限', '未评估原因'],
            code
        );
        assert.equal(rows[rows.length - 1].value, human, code);
    }
});

test('认不出的跳过原因原样露出裸码，不编中文', () => {
    const rows = describeProbeEvidence('char_token_ratio_unavailable', {
        chars: 0,
        output_tokens: 643,
        skip_reason: 'some_future_reason',
    });

    assert.equal(rows.find((r) => r.label === '未评估原因').value, 'some_future_reason');
});

test('认不出的键必须原样保留——丢掉它等于让证据面板假装完整', () => {
    const rows = describeProbeEvidence('some_future_probe', {
        brand_new_field: 42,
        another_one: 'hello',
    });

    assert.deepEqual(
        rows.map((r) => [r.label, r.value]),
        [
            ['brand_new_field', '42'],
            ['another_one', 'hello'],
        ]
    );
});

test('已知探针里夹了未知键时，未知键排在已知键之后而不是被吞掉', () => {
    const rows = describeProbeEvidence('empty_output_with_tokens', {
        output: 128,
        unexpected_extra: true,
    });

    assert.equal(rows[0].label, '输出 token');
    assert.equal(rows[1].label, 'unexpected_extra');
    assert.equal(rows[1].value, '是');
});

test('缺 evidence 或空对象时返回空数组，不抛异常', () => {
    assert.deepEqual(describeProbeEvidence('token_arithmetic', undefined), []);
    assert.deepEqual(describeProbeEvidence('token_arithmetic', {}), []);
});

test('null / 未定义的值显示成破折号而不是 "null" 字样', () => {
    const rows = describeProbeEvidence('token_arithmetic', {
        input: 1,
        output: null,
    });

    assert.equal(rows.find((r) => r.label === '输出 token').value, '—');
});

test('数字字符串也能参与算式子（后端 JSON 反序列化可能给字符串）', () => {
    const rows = describeProbeEvidence('token_arithmetic', {
        input: '1200',
        output: '300',
        sum: 1500,
        total: 1700,
    });

    assert.equal(rows.find((r) => r.label === '输入 + 输出').formula, '1200 + 300 = 1500');
});

test('展示顺序按探针码固定，跟对象里键的物理顺序无关', () => {
    // 故意把 diff 写在最前面，输出仍应该是 input 在前。
    const rows = describeProbeEvidence('token_arithmetic', {
        diff: 200,
        total: 1700,
        input: 1200,
        output: 300,
        sum: 1500,
    });

    assert.equal(rows[0].label, '输入 token');
    assert.equal(rows[rows.length - 1].label, '差额');
});
