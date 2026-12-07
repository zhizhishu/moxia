// Run on the Linux validation runner: node --test tests/searchable-select.test.cjs
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const jsx = (type, props) => ({ type, props });
function findAll(node, predicate, found = []) {
    if (Array.isArray(node)) node.forEach((child) => findAll(child, predicate, found));
    else if (node && typeof node === 'object') {
        if (predicate(node)) found.push(node);
        findAll(node.props?.children, predicate, found);
    }
    return found;
}
const find = (tree, predicate) => findAll(tree, predicate)[0];
const byRole = (tree, role) => find(tree, (node) => node.props?.role === role);
const optionsOf = (tree) => findAll(tree, (node) => node.props?.role === 'option');
function key(key, extra = {}) {
    return { key, nativeEvent: {}, preventDefault() {}, stopPropagation() {}, ...extra };
}

function mount(props) {
    const state = [];
    let cursor = 0;
    const React = {
        useState(initial) {
            const index = cursor++;
            if (!(index in state)) state[index] = typeof initial === 'function' ? initial() : initial;
            return [state[index], (next) => { state[index] = typeof next === 'function' ? next(state[index]) : next; }];
        },
        useRef(initial) {
            const index = cursor++;
            if (!(index in state)) state[index] = { current: initial };
            return state[index];
        },
        useId: () => 'select-test',
        useMemo: (fn) => fn(),
        useEffect() {},
    };
    const { SearchableSelect } = load('src/components/ui/searchable-select.tsx', {
        react: React,
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'lucide-react': { CheckIcon: 'CheckIcon', ChevronDownIcon: 'ChevronDownIcon', SearchIcon: 'SearchIcon', LoaderCircleIcon: 'LoaderCircleIcon' },
        '@/components/ui/popover': { Popover: 'Popover', PopoverContent: 'PopoverContent', PopoverTrigger: 'PopoverTrigger' },
        '@/lib/utils': { cn: (...classes) => classes.filter(Boolean).join(' ') },
    });
    return {
        render(patch = {}) { Object.assign(props, patch); cursor = 0; return SearchableSelect(props); },
    };
}

function open(mounted) {
    mounted.render().props.onOpenChange(true);
    return mounted.render();
}

test('SearchableSelect skips disabled options, protects IME Enter, and restores trigger focus', () => {
    const changes = [];
    const opens = [];
    const mounted = mount({
        id: 'owner', ariaLabel: 'Owner', value: 'a', onValueChange: (value) => changes.push(value),
        onOpenChange: (value) => opens.push(value), selectedLabel: 'Selected',
        options: [{ value: 'a', label: 'Alpha' }, { value: 'b', label: 'Beta', disabled: true }, { value: 'c', label: 'Charlie' }],
    });
    let tree = open(mounted);
    const trigger = byRole(tree, 'combobox');
    const list = byRole(tree, 'listbox');
    assert.equal(trigger.props.id, 'owner');
    assert.equal(trigger.props['aria-label'], 'Owner');
    assert.equal(trigger.props['aria-expanded'], true);
    assert.equal(trigger.props['aria-controls'], list.props.id);
    assert.ok(find(tree, (node) => node.type === 'CheckIcon'));
    assert.ok(find(tree, (node) => node.props?.className === 'sr-only' && node.props.children === 'Selected'));
    const input = () => find(tree, (node) => node.type === 'input');
    assert.equal(input().props['aria-label'], 'Owner: 输入关键词搜索…');
    input().props.onKeyDown(key('ArrowDown'));
    tree = mounted.render();
    assert.equal(input().props['aria-activedescendant'], optionsOf(tree)[2].props.id);
    input().props.onKeyDown(key('Enter', { nativeEvent: { isComposing: true } }));
    input().props.onKeyDown(key('Enter', { keyCode: 229 }));
    assert.deepEqual(changes, []);
    input().props.onKeyDown(key('ArrowUp'));
    tree = mounted.render();
    assert.equal(input().props['aria-activedescendant'], optionsOf(tree)[0].props.id);
    input().props.onKeyDown(key('ArrowDown'));
    tree = mounted.render();
    input().props.onKeyDown(key('Enter'));
    tree = mounted.render();
    assert.deepEqual(changes, ['c']);
    assert.equal(tree.props.open, false);
    assert.deepEqual(opens, [true, false]);
    let focused = false;
    byRole(tree, 'combobox').props.ref.current = { focus: () => { focused = true; } };
    find(tree, (node) => node.type === 'PopoverContent').props.onCloseAutoFocus({ preventDefault() {} });
    assert.equal(focused, true);
    for (const option of optionsOf(tree)) assert.match(option.props.className, /max-sm:min-h-11/);
});

test('SearchableSelect groups in first-seen order, exposes badges, and honors remote controlled search', () => {
    const queries = [];
    const mounted = mount({
        value: 'b', onValueChange() {}, searchQuery: '', onSearchQueryChange: (query) => queries.push(query),
        options: [
            { value: 'a', label: 'Alpha', group: 'First', badge: 0, muted: true },
            { value: 'b', label: 'Beta', group: 'Second' },
            { value: 'c', label: 'Charlie', group: 'First' },
        ],
    });
    let tree = open(mounted);
    assert.deepEqual(optionsOf(tree).map((node) => node.props.children[0].props.children), ['Alpha', 'Charlie', 'Beta']);
    assert.ok(find(tree, (node) => node.props?.className?.includes('tabular-nums') && node.props.children === 0));
    assert.match(optionsOf(tree)[0].props.className, /text-muted-foreground/);
    find(tree, (node) => node.type === 'input').props.onChange({ target: { value: 'Beta' } });
    assert.deepEqual(queries, ['Beta']);
    tree = mounted.render();
    assert.equal(find(tree, (node) => node.type === 'input').props.value, '', 'controlled query waits for its owner');
    tree = mounted.render({ searchQuery: 'Beta' });
    assert.equal(optionsOf(tree).length, 1);
    tree = mounted.render({ searchQuery: 'server query', remoteSearch: true, loading: true, footerHint: 'More results' });
    assert.equal(optionsOf(tree).length, 3, 'server results are not filtered locally');
    assert.equal(byRole(tree, 'listbox').props['aria-busy'], true);
    assert.ok(find(tree, (node) => node.type === 'LoaderCircleIcon'));
    assert.ok(find(tree, (node) => node.props?.['aria-live'] === 'polite'));
});

test('SearchableSelect custom value supports empty results and Enter without duplicate exact values', () => {
    const changes = [];
    const mounted = mount({
        onValueChange: (value) => changes.push(value), options: [{ value: 'known', label: 'Known' }],
        allowCustomValue: true, customValueLabel: (query) => `Use ${query}`,
    });
    let tree = open(mounted);
    find(tree, (node) => node.type === 'input').props.onChange({ target: { value: '  custom  ' } });
    tree = mounted.render();
    assert.equal(optionsOf(tree).length, 1);
    assert.equal(optionsOf(tree)[0].props.children[0].props.children, 'Use custom');
    find(tree, (node) => node.type === 'input').props.onKeyDown(key('Enter'));
    assert.deepEqual(changes, ['custom']);
    tree = open(mounted);
    find(tree, (node) => node.type === 'input').props.onChange({ target: { value: 'known' } });
    assert.equal(optionsOf(mounted.render()).length, 1);
});

test('SearchableSelect remote custom query is the default Enter choice, not a stale result', () => {
    const changes = [];
    const mounted = mount({
        value: 'custom', onValueChange: (value) => changes.push(value), remoteSearch: true, allowCustomValue: true,
        customValueLabel: (query) => `Use ${query}`, options: [{ value: 'old', label: 'Old result' }],
    });
    let tree = open(mounted);
    assert.equal(byRole(tree, 'combobox').props.children[0].props.children, 'custom');
    find(tree, (node) => node.type === 'input').props.onChange({ target: { value: ' new ' } });
    tree = mounted.render();
    const input = find(tree, (node) => node.type === 'input');
    assert.equal(input.props['aria-activedescendant'], optionsOf(tree)[1].props.id);
    input.props.onKeyDown(key('Enter'));
    assert.deepEqual(changes, ['new']);
});

test('SearchableSelect trigger keyboard opening and empty-state announcement keep list semantics', () => {
    const mounted = mount({ onValueChange() {}, options: [], emptyText: 'No results', align: 'end', disabled: true });
    let tree = mounted.render();
    assert.equal(byRole(tree, 'combobox').props.disabled, true);
    tree = mounted.render({ disabled: false, options: [{ value: 'one', label: 'One', muted: true }] });
    byRole(tree, 'combobox').props.onKeyDown(key('ArrowUp'));
    tree = mounted.render();
    assert.equal(tree.props.open, true);
    assert.match(optionsOf(tree)[0].props.className, /text-accent-foreground/);
    assert.doesNotMatch(optionsOf(tree)[0].props.className, /text-muted-foreground/);
    assert.equal(find(tree, (node) => node.type === 'PopoverContent').props.align, 'end');
    tree = mounted.render({ options: [] });
    assert.equal(byRole(tree, 'status').props.children, 'No results');
    assert.equal(byRole(tree, 'status').props['aria-live'], 'polite');
});

test('SearchableSelect non-searchable list handles disabled-only results and Escape', () => {
    const changes = [];
    const mounted = mount({ onValueChange: (value) => changes.push(value), searchable: false,
        options: [{ value: 'off', label: 'Unavailable', disabled: true }] });
    let tree = open(mounted);
    assert.equal(find(tree, (node) => node.type === 'input'), undefined);
    byRole(tree, 'listbox').props.onKeyDown(key('ArrowDown'));
    tree = mounted.render();
    byRole(tree, 'listbox').props.onKeyDown(key('Enter'));
    assert.deepEqual(changes, []);
    byRole(tree, 'listbox').props.onKeyDown(key('Escape'));
    assert.equal(mounted.render().props.open, false);
});

test('B3 non-log control inventory has no native selects and stays within source line caps', () => {
    const files = [
        'key/components/key-guide-dialog.tsx', 'key/components/key-drawer.tsx',
        'access-plan/components/global-route-mode-select.tsx', 'access-plan/components/route-request-dialog.tsx',
        'access-plan/components/route-flow-canvas.tsx', 'user/components/plan-picker.tsx',
        'user/components/users-mutate-drawer.tsx', 'setting/ErrorRulesEditor.tsx',
        'setting/system/FingerprintSections.tsx', 'setting/system/RegistrationSection.tsx',
        'setting/system/UserSections.tsx', 'prompt/merge-preview.tsx', 'prompt/RedTeamLab.tsx', 'prompt/RedTeamV2.tsx',
    ];
    assert.equal(files.length, 14);
    for (const file of files) {
        const source = readFileSync(path.resolve(__dirname, '../src/components/modules', file), 'utf8');
        assert.doesNotMatch(source, /<select\b/, file);
        const lines = source.split('\n').length - Number(source.endsWith('\n'));
        assert.ok(lines <= (file.endsWith('key-drawer.tsx') ? 547 : 500), `${file}: ${lines} lines`);
    }
    for (const [file, cap] of [['ui/searchable-select.tsx', 380], ['modules/key/components/key-family-picker.tsx', 160]]) {
        const source = readFileSync(path.resolve(__dirname, '../src/components', file), 'utf8');
        assert.ok(source.split('\n').length - Number(source.endsWith('\n')) <= cap, file);
    }
});

test('Select sentinel maps only view-layer emptiness and round-trips real values', () => {
    const { SELECT_ALL_SENTINEL, toSelectValue, fromSelectValue } = load('src/components/ui/select.tsx', {
        '@radix-ui/react-select': {}, 'lucide-react': {}, '@/lib/utils': {},
    });
    for (const empty of ['', null, undefined]) assert.equal(toSelectValue(empty), SELECT_ALL_SENTINEL);
    assert.equal(fromSelectValue(SELECT_ALL_SENTINEL), '');
    assert.equal(fromSelectValue(toSelectValue('video')), 'video');
});
