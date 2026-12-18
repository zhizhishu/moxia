const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const base = 'src/components/modules/channel/';
const b64 = (x) => Buffer.from(x).toString('base64');
const k1 = 'sk-fixture-alpha-123456789', k2 = 'sk-fixture-beta-123456789';
function setup(initial) {
    const states = [];
    let cursor, data = { keys: initial };
    const errors = [];
    const element = (type, props) => ({ type, props });
    const { useKeysSection } = load(base + 'form/KeysSection.tsx', {
        react: { useEffect() {}, useState(value) {
            const i = cursor++; if (!(i in states)) states[i] = value;
            return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }];
        } },
        'react/jsx-runtime': { jsxs: element, jsx: element, Fragment: 'fragment' },
        'next-intl': { useTranslations: () => (key) => key }, 'lucide-react': { Plus: 'plus', X: 'x' },
        '@/components/ui/button': { Button: 'btn' }, '@/components/ui/input': { Input: 'input' },
        '@/components/ui/switch': { Switch: 'switch' }, '@/lib/utils': { cn: () => '' },
        '@/components/common/Toast': { toast: { error: (key) => errors.push(key), success() {} } },
        './KeyDecodeActions': { KeyDecodeActions: 'actions' },
    });
    function elements() {
        const all = [];
        const visit = (v) => { if (Array.isArray(v)) return v.forEach(visit); if (!v?.props) return; all.push(v); visit(v.props.children); };
        cursor = 0;
        visit(useKeysSection({ formData: data, onFormDataChange: (v) => { data = v; }, t: (key) => key }));
        return all;
    }
    const input = () => elements().find((v) => v.props.onPaste);
    function paste(text, partial = false) {
        let prevented = false;
        const value = data.keys[0].channel_key;
        input().props.onPaste({ clipboardData: { getData: () => text }, preventDefault() { prevented = true; },
            currentTarget: { value, selectionStart: partial ? 1 : 0, selectionEnd: partial ? 1 : value.length } });
        return prevented;
    }
    return { keys: () => data.keys, errors, paste, input, elements, actions: () => elements().find((v) => v.type === 'actions').props };
}
test('only whole-field paste replaces a saved key; ID, enabled and remark survive; undo restores exact rows', () => {
    const initial = [{ id: 14, remark: 'fixture', enabled: false, channel_key: k1 }];
    const ui = setup(initial);
    assert.equal(ui.paste(b64(k2), true), false);
    assert.equal(ui.keys(), initial);
    assert.equal(ui.paste(b64(k2)), true);
    assert.deepEqual(ui.keys(), [{ ...initial[0], channel_key: k2 }]);
    ui.actions().onUndo();
    assert.equal(ui.keys(), initial);
    ui.paste(b64(k2));
    ui.input().props.onChange({ target: { value: 'edited-fixture' } });
    assert.equal(ui.actions().onUndo, undefined);
});
test('single-element JSON array unpacks; multiple keys append; ambiguous decoding waits for explicit action', () => {
    const ui = setup([{ enabled: true, channel_key: '' }]);
    assert.ok(ui.paste(JSON.stringify([k1])));
    assert.deepEqual(ui.keys().map((k) => k.channel_key), [k1]);
    assert.ok(ui.paste(b64([k1, k2].join('\n'))));
    assert.deepEqual(ui.keys().map((k) => k.channel_key), [k1, k2]);
    const encoded = b64('opaque-fixture-token');
    assert.equal(ui.paste(encoded), false);
    ui.input().props.onChange({ target: { value: encoded } });
    ui.elements().find((v) => v.props.onFocus).props.onFocus();
    assert.equal(ui.keys()[0].channel_key, encoded);
    ui.actions().onDecode();
    assert.equal(ui.keys()[0].channel_key, 'opaque-fixture-token');
});
test('decoding is local; preview key changes use revision/identity checks before accepting probe responses', () => {
    const read = (f) => readFileSync(join(__dirname, '..', base, f), 'utf8');
    const hook = read('usePasteImport.ts');
    assert.match(hook, /patch\.keys !== undefined[\s\S]{0,155}discoveredModels: \[\]/);
    assert.match(hook, /item\.id === id && item\.revision === revision/);
    assert.match(hook, /if \(!current\(\)\) return false/);
    for (const file of ['form/key-base64.ts', 'form/key-import.ts', 'form/csv-key-preprocess.ts', 'form/KeyDecodeActions.tsx']) {
        assert.doesNotMatch(read(file), /localStorage|sessionStorage|console\.|fetch\(|XMLHttpRequest/);
    }
});
