// Run from web/: node --test tests/channel-priority-ui-hidden.test.cjs
//
// 渠道页不再展示后端遗留的 priority（旧 P0 优先级）：
//   - Card.tsx 不再画 P{channel.priority} 徽章，metadata 行没有空占位；
//   - Form.tsx / form/BasicSections.tsx 不再有 priorityField，手机调度摘要不再拼「优先级 0 ·」；
//   - 但 priority 仍由 createPayload.ts / CardContent.tsx / form/useChannelTest.ts 静默携带：
//     编辑渠道不会把库里遗留的 priority 抹掉（后端字段照旧往返）；
//   - web/src/components/modules/access-plan 只读：那里不许出现渠道优先级徽章
//     （方案自己还有 target 级 priority，那是路由排序，不是这里的东西）。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const SRC = path.join(__dirname, '..', 'src');
const read = (rel) => fs.readFileSync(path.join(SRC, rel), 'utf8');

test('渠道卡片：没有 P{channel.priority} 徽章，编号与协议仍然紧邻', () => {
    const card = read('components/modules/channel/Card.tsx');
    assert.doesNotMatch(card, /P\{\s*channel\.priority/, 'Card.tsx 不许再画优先级徽章');
    assert.doesNotMatch(card, /channel\.priority/, 'Card.tsx 不再读 priority');
    // 摘掉徽章不许留下分隔符或空占位：编号 span 后面直接就是协议标签。
    assert.match(card, /<span>#\{channel\.id\}<\/span>\s*<span>\{family\.shortLabel\}<\/span>/);
});

test('渠道表单：桌面与手机都没有优先级输入，调度摘要只剩分流策略', () => {
    const form = read('components/modules/channel/Form.tsx');
    const basic = read('components/modules/channel/form/BasicSections.tsx');
    for (const [name, source] of [['Form.tsx', form], ['form/BasicSections.tsx', basic]]) {
        assert.doesNotMatch(source, /priorityField/, `${name} 不许再引用 priorityField`);
        assert.doesNotMatch(source, /\bt\(\s*['"]priority['"]\s*\)/, `${name} 不许再渲染 t('priority')`);
        assert.doesNotMatch(source, /formData\.priority/, `${name} 不许再回填 priority`);
    }
    assert.match(form, /<MobileSection title=\{t\('mobileSection\.scheduling'\)\} summary=\{strategyLabel\}>/,
        '手机调度摘要只给分流策略名');
});

test('payload / 渠道详情 / 测试链路照旧静默携带 priority', () => {
    const payload = read('components/modules/channel/createPayload.ts');
    const content = read('components/modules/channel/CardContent.tsx');
    const testHook = read('components/modules/channel/form/useChannelTest.ts');
    for (const [name, source] of [
        ['createPayload.ts', payload],
        ['CardContent.tsx', content],
        ['form/useChannelTest.ts', testHook],
    ]) {
        assert.match(source, /priority/, `${name} 必须继续携带 priority`);
    }
    assert.match(payload, /priority: formData\.priority/, '新建载荷照旧把 priority 发出去');
    assert.match(content, /priority: channel\.priority \?\? 0/, '编辑回填照旧读 priority');
});

test('access-plan 模块只读：没有渠道优先级徽章', () => {
    const dir = path.join(SRC, 'components/modules/access-plan');
    assert.ok(fs.existsSync(dir), 'web/src/components/modules/access-plan 必须存在');
    const files = [];
    const walk = (current) => {
        for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
            const full = path.join(current, entry.name);
            if (entry.isDirectory()) walk(full);
            else if (/\.tsx?$/.test(entry.name)) files.push(full);
        }
    };
    walk(dir);
    assert.ok(files.length > 0, 'access-plan 模块里要有源码可查');
    for (const file of files) {
        const source = fs.readFileSync(file, 'utf8');
        const name = path.basename(file);
        assert.doesNotMatch(source, /P\{\s*channel\.priority/, `${name}: 不许出现渠道优先级徽章`);
        assert.doesNotMatch(source, /channel\.priority/, `${name}: 不许读渠道的 priority`);
    }
});
