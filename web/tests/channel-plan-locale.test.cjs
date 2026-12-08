// Run from web/: node --test tests/channel-plan-locale.test.cjs
//
// 三种语言（zh_hans / zh_hant / en）的渠道方案词条与文件卫生：
//   - 方案绑定的 5 个新词条三语齐全、值逐条锁定
//   - 全字典叶子键、占位符三语完全一致
//   - UTF-8 无 BOM、单个结尾换行、保留现有多行缩进（不压成一行）
//   - 限流卡的旧词条（gateNoQueueHint / gateQueueNeedsLimit / gateUnlimited / gateSummaryLine 等）
//     即使源码不再引用也**继续保留**：它们属于历史键，删了会让旧客户端/回滚版本缺词
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const raw = Object.fromEntries(LOCALES.map((name) => [
    name,
    fs.readFileSync(path.join(__dirname, '../public/locale', `${name}.json`), 'utf8'),
]));
const parsed = Object.fromEntries(LOCALES.map((name) => [name, JSON.parse(raw[name])]));
const at = (dictionary, key) => key.split('.').reduce((value, part) => value?.[part], dictionary);

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    }).sort();
}
const placeholders = (value) => [...new Set([...String(value).matchAll(/\{([A-Za-z][\w]*)\s*[,}]/g)].map((match) => match[1]))].sort();

const NEW_KEYS = {
    'channel.card.unboundPlan': ['未绑定方案', '未綁定方案', 'No plan'],
    'channel.form.accessPlans': ['绑定方案', '綁定方案', 'Bound Plans'],
    'channel.form.accessPlansEmpty': ['暂无可选方案', '暫無可選方案', 'No plans available'],
    'channel.form.accessPlansUnbound': ['未绑定', '未綁定', 'Unbound'],
    'channel.form.accessPlansCount': ['已选 {count} 个', '已選 {count} 個', '{count} selected'],
};
// 源码已经不再直接渲染这些键（提示改成按钮 title / 摘要只在有闸门时出现），
// 但词条继续保留：它们是既有对外文案，删掉等于给回滚版本和缓存的旧前端断词。
const RETAINED_GATE_KEYS = [
    'channel.form.gateNoQueueHint',
    'channel.form.gateQueueNeedsLimit',
    'channel.form.gateUnlimited',
    'channel.form.gateMaxPhrase',
    'channel.form.gateRpmPhrase',
    'channel.form.gateSummaryLine',
    'channel.form.gateSummaryQueue',
    'channel.form.gateSummaryReject',
];

test('新词条：三语逐条对上，值不是占位符也不是空串', () => {
    for (const [key, expected] of Object.entries(NEW_KEYS)) {
        for (const [index, name] of LOCALES.entries()) {
            const value = at(parsed[name], key);
            assert.equal(typeof value, 'string', `${name}: ${key} 必须是字符串`);
            assert.equal(value, expected[index], `${name}: ${key}`);
            assert.ok(value.trim(), `${name}: ${key} 不能是空白`);
        }
    }
});

test('新词条：占位符三语一致（{count} 只在计数键里）', () => {
    for (const key of Object.keys(NEW_KEYS)) {
        const expected = placeholders(NEW_KEYS[key][0]);
        for (const name of LOCALES) {
            assert.deepEqual(placeholders(at(parsed[name], key)), expected, `${name}: ${key} 占位符`);
        }
    }
    assert.deepEqual(placeholders(at(parsed.zh_hans, 'channel.form.accessPlansCount')), ['count']);
});

test('全字典叶子键与占位符三语完全一致（方案词条没有只在一边漏加）', () => {
    const expected = leafKeys(parsed.zh_hans);
    for (const name of LOCALES.slice(1)) {
        assert.deepEqual(leafKeys(parsed[name]), expected, `${name} 键集与 zh_hans 不一致`);
    }
    for (const key of expected) {
        const base = placeholders(at(parsed.zh_hans, key));
        for (const name of LOCALES.slice(1)) {
            assert.deepEqual(placeholders(at(parsed[name], key)), base, `${name}: ${key} 占位符不一致`);
        }
    }
});

test('限流卡旧词条继续留在三语里（不因为源码不再引用就删）', () => {
    for (const key of RETAINED_GATE_KEYS) {
        for (const name of LOCALES) {
            const value = at(parsed[name], key);
            assert.equal(typeof value, 'string', `${name}: ${key} 必须保留`);
            assert.ok(value.trim(), `${name}: ${key} 不能是空白`);
        }
    }
    // gateUnlimited 仍是摘要里的分句参数，gateSummaryLine 仍带 {max}/{rpm}/{full}
    for (const name of LOCALES) {
        assert.deepEqual(placeholders(at(parsed[name], 'channel.form.gateSummaryLine')), ['full', 'max', 'rpm']);
    }
});

test('文件卫生：UTF-8 无 BOM、单个结尾换行、保留 2 空格多行缩进（不压成一行）', () => {
    for (const name of LOCALES) {
        const source = raw[name];
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${name}: 不许有 BOM`);
        assert.ok(source.endsWith('\n'), `${name}: 结尾要有换行`);
        assert.ok(!source.endsWith('\n\n'), `${name}: 只留一个结尾换行`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${name}: 不许有行尾空白`);
        assert.ok(source.split('\n').length > 100, `${name}: 不要压成一行 JSON`);
        assert.equal(source.replace(/\r\n/g, '\n'), `${JSON.stringify(parsed[name], null, 2)}\n`,
            `${name}: 必须与 JSON.parse→stringify(2 空格) 逐字节一致（只换词条，不重排格式）`);
    }
});
