const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const read = (file) => fs.readFileSync(path.join(__dirname, '..', file), 'utf8');
const folder = 'src/components/modules/channel/';
const jsx = (type, props) => ({ type, props });
const jsxRuntime = { jsx, jsxs: jsx, Fragment: 'Fragment' };
const { DesktopSectionNav, DesktopSectionPanel, revealInvalidField } = load(folder + 'form/DesktopSectionNav.tsx', {
    'react/jsx-runtime': jsxRuntime, 'react-dom': { flushSync: (run) => run() },
    '@/lib/utils': { cn: (...v) => v.filter(Boolean).join(' ') },
    '../channel-utils': { channelProtectionFields: (data) => ({ circuit_mode: data.circuit_mode }) },
});
const data = {
    max_concurrent: 0, rpm_limit: 80, tpm_limit: 1200, circuit_mode: 'gentle',
    channel_proxy: '', cloak_shape: '', cloak_mode: 'auto', match_regex: '', param_override: '{"x":1}',
};

test('four named tabs select on click and keyboard; panel IDs and badges follow the form', () => {
    const changes = [];
    const focus = [];
    let active = 'basic';
    const render = () => DesktopSectionNav({ idPrefix: 'test', active, formData: data,
        t: (k, args) => args ? k + ':' + args.count : k,
        onChange: (s) => { changes.push(s); active = s; },
    });
    const group = render();
    const buttons = group.props.children;
    assert.equal(group.props.role, 'tablist');
    assert.deepEqual(buttons.map((b) => b.props.id), ['basic', 'limits', 'protect', 'advanced'].map((k) => 'test-tab-' + k));
    assert.deepEqual(buttons.map((b) => b.props.tabIndex), [0, -1, -1, -1]);
    assert.equal(buttons[1].props.children[1].props.children, 'RPM 80 · TPM 1200');
    assert.equal(buttons[2].props.children[1].props.children, 'protection.gentle');
    assert.equal(buttons[3].props.children[1].props.children, 'desktopSections.configured:1');
    buttons[1].props.onClick();
    assert.equal(render().props.children[1].props['aria-selected'], true);
    const tabs = buttons.map((_, i) => ({ focus: () => focus.push(i) }));
    const press = (index, key) => render().props.children[index].props.onKeyDown({
        key, preventDefault() {}, currentTarget: { parentElement: { querySelectorAll: () => tabs } },
    });
    press(1, 'End'); press(3, 'ArrowRight'); press(0, 'ArrowLeft'); press(3, 'Home');
    assert.deepEqual(changes, ['limits', 'advanced', 'basic', 'advanced', 'basic']);
    assert.deepEqual(focus, [3, 0, 3, 0]);
    const draft = jsx('textarea', { defaultValue: 'unsaved' });
    for (const selected of ['basic', 'advanced', 'basic']) {
        const panel = DesktopSectionPanel({ idPrefix: 'test', active: selected, section: 'advanced', children: draft });
        assert.equal(panel.props.id, buttons[3].props['aria-controls']);
        assert.equal(panel.props['aria-labelledby'], buttons[3].props.id);
        assert.equal(panel.props.children, draft);
        assert.equal(panel.props.hidden, selected !== 'advanced');
    }
});

test('invalid submission reveals its section before focus and the native error; valid submission passes', () => {
    for (const target of ['basic', 'limits', 'protect', 'advanced']) {
        const steps = [];
        const field = {
            closest: () => ({ getAttribute: () => target }),
            focus: () => steps.push('focus'), reportValidity: () => steps.push('report'),
        };
        assert.equal(revealInvalidField({ querySelector: () => field }, (section) => steps.push(section)), true);
        assert.deepEqual(steps, [target, 'focus', 'report']);
    }
    assert.equal(revealInvalidField({ querySelector: () => null }, () => assert.fail()), false);
    const form = read(folder + 'Form.tsx');
    assert.match(form, /<form noValidate onSubmit=[\s\S]+?revealInvalidField\(event.currentTarget, setSection\)[\s\S]+?event.preventDefault\(\); return;[\s\S]+?onSubmit\(event\);/);
    assert.match(form, /section="protect">[\s\S]*?\{breakerBlock\}[\s\S]*?\{probeBlock\}/);
    assert.match(read(folder + 'form/SchedulingSections.tsx'), /md:grid-cols-3[^>]*>[\s\S]+?-max-concurrent[\s\S]+?-rpm-limit[\s\S]+?-tpm-limit/);
});

test('create and edit share the desktop cap; quick import hides rather than unmounting either draft', () => {
    const create = read(folder + 'Create.tsx');
    assert.match(create, /md:max-w-6xl/);
    assert.match(read(folder + 'Card.tsx'), /md:max-w-6xl/);
    assert.match(create, /\[importOpen, setImportOpen\] = useState\(false\)/);
    assert.match(create, /id="new-channel-import" hidden=\{!importOpen\}>\s*<ChannelImportCSV\b/);
    assert.match(create, /<div ref=\{formTopRef\} hidden=\{importOpen\}>[\s\S]+?<ChannelForm/);
    assert.match(create, /setFormData\(\(prev\) => mergeDraftIntoFormData[\s\S]+?setImportOpen\(false\)/);
    const edit = read(folder + 'CardContent.tsx');
    assert.doesNotMatch(edit, /setAdvancedOpen|<TabsContents>/);
    assert.match(edit, /<header[\s\S]+?channel.name[\s\S]+?#\{channel.id\}[\s\S]+?<\/header>/);
    assert.match(edit, /form=\{`channel-edit-form-\$\{channel.id\}`\}/);
});

test('all three locales name the OpenAI fallback, and only category fields opt into it', () => {
    for (const [locale, expected] of [['zh_hans', '官方默认'], ['zh_hant', '官方預設'], ['en', 'Official default']]) {
        const messages = JSON.parse(read('public/locale/' + locale + '.json'));
        assert.equal(messages.riskAudit.openai.officialDefault, expected);
        assert.match(messages.riskAudit.openai.thresholdGuide, /0\.05/);
    }
    const methods = read('src/components/modules/risk-audit/risk-methods.tsx');
    assert.match(methods, /openai.thresholdGuide[\s\S]+?OPENAI_MODERATION_CATEGORIES.map[\s\S]+?placeholder=\{t\('openai.officialDefault'\)\}/);
    assert.match(read('src/components/modules/risk-audit/risk-fields.tsx'), /placeholder = '—'[\s\S]+?placeholder=\{placeholder\}/);
});
