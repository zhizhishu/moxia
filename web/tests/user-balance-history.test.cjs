const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const messages = Object.fromEntries(['en', 'zh_hans', 'zh_hant'].map((locale) =>
    [locale, JSON.parse(readFileSync(path.join(__dirname, '../public/locale', locale + '.json'), 'utf8')).user.drawer.ledger]));
const jsx = (type, props) => ({ type, props });
function nodes(node, type) {
    if (Array.isArray(node)) return node.flatMap((item) => nodes(item, type));
    if (!node || typeof node !== 'object') return [];
    return [...(node.type === type ? [node] : []), ...nodes(node.props.children, type)];
}
function words(node) {
    if (Array.isArray(node)) return node.map(words).join('');
    if (typeof node === 'string' || typeof node === 'number') return String(node);
    return node && typeof node === 'object' ? words(node.props.children) : '';
}
function mount(result, locale = 'en') {
    const state = [], queries = [];
    let cursor = 0;
    const { UserBalanceHistory } = load('src/components/modules/user/components/user-quota-dialog.tsx', {
        react: { useState(initial) {
            const i = cursor++;
            if (!(i in state)) state[i] = initial;
            return [state[i], (v) => { state[i] = typeof v === 'function' ? v(state[i]) : v; }];
        } },
        'react/jsx-runtime': { jsx, jsxs: jsx },
        'next-intl': { useTranslations(namespace) {
            assert.equal(namespace, 'user.drawer.ledger');
            return (key, values = {}) => {
                assert.equal(typeof messages[locale][key], 'string', locale + ':' + key);
                return messages[locale][key].replace(/\{(\w+)\}/g, (_, k) => String(values[k]));
            };
        } },
        '@/api/endpoints/user': { useUserBalanceLog(...args) { queries.push(args); return result; } },
        '@/components/ui/select': Object.fromEntries(['Select', 'SelectContent', 'SelectItem', 'SelectTrigger', 'SelectValue'].map((k) => [k, k])),
        '@/components/ui/dialog': {}, '@/components/common/Toast': {}, './ui-bits': {}, 'lucide-react': {},
        '@/lib/utils': { cn: (...s) => s.filter(Boolean).join(' ') }, './shared': { useRelTime: () => () => 'NOW' },
    });
    const render = () => { cursor = 0; return UserBalanceHistory({ userId: 41 }); };
    return { render, queries, select(mode) { nodes(render(), 'Select')[0].props.onValueChange(mode); return render(); } };
}

const row = (id, mode, delta, extra = {}) => ({ id, mode, delta, created_at: 1, ...extra });
const long = '00009007199254740993-' + 'c'.repeat(90);
test('list and filters use operation type, not actor, reason or delta sign; IDs stay opaque and complete', () => {
    const data = [
        row(6, 'set', -3, { reason: 'refund', actor_name: 'Admin A' }),
        row(5, 'subtract', -1), row(4, 'add', 1),
        row(3, 'new-version', 0), row(2, 'charge', -0.000001, { task_id: long, receipt_id: 'charge:' + long }),
        row(1, 'refund', 0.000001, { task_id: long, receipt_id: 'refund:' + long }),
    ];
    for (const [locale, labels] of Object.entries(messages)) {
        const ui = mount({ data }, locale);
        const first = ui.render();
        assert.deepEqual(ui.queries, [[41, 50]]);
        assert.deepEqual(nodes(first, 'SelectItem').map(words), ['all','charge','refund','add','subtract','set'].map((key) => labels[key]));
        assert.ok(words(nodes(first, 'h5')[0]).includes('6'));
        assert.equal(nodes(first, 'li').length, 5);
        assert.ok(words(nodes(first, 'li')[0]).includes(labels.set));
        assert.ok(words(nodes(first, 'li')[0]).includes('Admin A'));
        assert.ok(words(nodes(first, 'li')[3]).includes('new-version'));
        nodes(first, 'button')[0].props.onClick();
        assert.equal(nodes(ui.render(), 'li').length, 6);
        for (const [mode, display, prefix] of [['charge', '-$0.000001', 'charge:'], ['refund', '+$0.000001', 'refund:']]) {
            const found = nodes(ui.select(mode), 'li');
            assert.equal(found.length, 1);
            assert.deepEqual(nodes(found, 'bdi').map(words), [display, long, prefix + long]);
            assert.ok(words(found).includes(labels[mode]));
        }
        assert.equal(nodes(ui.select('all'), 'li').length, 5, 'filter change resets local display limit');
        for (const mode of ['set', 'add', 'subtract']) {
            const found = nodes(ui.select(mode), 'li');
            assert.equal(found.length, 1);
            assert.ok(words(found).includes(labels[mode]));
            assert.equal(nodes(found, 'bdi').length, 1, 'legacy records have no fabricated reference');
        }
        assert.ok(ui.queries.every((args) => args.length === 2 && args[0] === 41 && args[1] === 50));
    }
});

test('signed actual delta is authoritative; zero and negative zero are unsigned; errors do not expose cached rows', () => {
    const ui = mount({ data: [
        row(4, 'set', 0), row(3, 'charge', -0), row(2, 'refund', 1.234567), row(1, '', Number.NaN),
    ] });
    assert.deepEqual(nodes(ui.render(), 'bdi').map(words), ['$0.00', '$0.00', '+$1.234567', '—']);
    assert.ok(words(nodes(ui.render(), 'li')[3]).includes(messages.en.unknown));
    assert.equal(words(nodes(ui.select('subtract'), 'p')), messages.en.noMatch);
    assert.equal(words(mount({ data: [] }).render()), messages.en.empty);
    assert.equal(words(mount({}).render()), messages.en.loading);
    assert.equal(words(mount({ isError: true, data: [row(1, 'refund', 7, { receipt_id: long })] }).render()), messages.en.unavailable);
});

test('the admin drawer mounts the ledger; the adjustment endpoint keeps its three write modes', () => {
    const src = (file) => readFileSync(path.join(__dirname, '../src/', file), 'utf8');
    assert.match(src('components/modules/user/components/users-mutate-drawer.tsx'), /<UserBalanceHistory userId=\{user\.id\}/);
    const api = src('api/endpoints/user/management.ts');
    assert.match(api, /type UserBalanceMode = 'add' \| 'subtract' \| 'set';/);
    assert.match(api, /mutationFn: \(data: \{ id: number; mode: UserBalanceMode;/);
    assert.match(api, /\['users', 'balance-log', viewer, id, limit\]/);
});
