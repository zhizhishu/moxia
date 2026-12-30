const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findElement, text, widgets } = require('./hlwy-harness.cjs');

function mount(props) {
    const runtime = createRuntime();
    const { ExpandableValue } = load('src/components/modules/log/ExpandableValue.tsx', {
        react: runtime.react,
        '@/components/ui/dialog': widgets('Dialog DialogContent DialogHeader DialogTitle'),
    });
    return () => runtime.render(ExpandableValue, props);
}

const byType = (tree, type) => findElement(tree, (node) => node.type === type);

test('完整值可悬停查看，也可点击展开并关闭，不触发外层卡片', () => {
    const props = { children: 'trunc…', label: '请求模型', value: 'claude-sonnet-4-5-20250929' };
    const render = mount(props);
    const initial = render();
    assert.ok(findElement(initial, (node) => node.props.title === props.value));
    assert.equal(byType(initial, 'Dialog').props.open, false);
    const button = byType(initial, 'button');
    assert.equal(text(button), props.children);
    let stopped = false;
    button.props.onClick({ stopPropagation: () => { stopped = true; } });
    assert.equal(stopped, true, '点击全文不能同时打开详情弹窗');

    const dialog = byType(render(), 'Dialog');
    assert.equal(dialog.props.open, true);
    assert.equal(text(byType(dialog, 'DialogTitle')), props.label);
    assert.ok(text(dialog).includes(props.value));
    dialog.props.onOpenChange(false);
    assert.equal(byType(render(), 'Dialog').props.open, false);
});

test('没有完整值时只渲染原样内容，不凭空造一个空抽屉', () => {
    for (const value of [undefined, '', null]) {
        const tree = mount({ children: 'abc', label: '请求模型', value })();
        assert.equal(text(tree), 'abc');
        assert.equal(byType(tree, 'button'), undefined);
        assert.equal(byType(tree, 'Dialog'), undefined);
    }
});
