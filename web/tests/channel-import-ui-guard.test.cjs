// Run from web/: node --test tests/channel-import-ui-guard.test.cjs
// Static guardrails plus the form's model selection hook; no network or browser.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');
const { createRuntime, findAll, findElement, text, widgets } = require('./hlwy-harness.cjs');

const ROOT = path.resolve(__dirname, '../..');
const CHANNEL = 'web/src/components/modules/channel';
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const sourceFiles = (dir) => fs.readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const file = path.join(dir, entry.name);
    if (entry.isDirectory()) return sourceFiles(file);
    return entry.isFile() && /\.tsx?$/.test(entry.name) ? [file] : [];
});
const placeholders = (value) => [...new Set([...value.matchAll(/\{([A-Za-z][\w]*)\}/g)]
    .map((match) => match[1]))].sort();
function leaves(value, prefix = '') {
    assert.ok(value && typeof value === 'object' && !Array.isArray(value), prefix || 'quickImport');
    return Object.fromEntries(Object.entries(value).flatMap(([key, child]) => {
        const name = prefix ? `${prefix}.${key}` : key;
        if (child && typeof child === 'object' && !Array.isArray(child)) {
            return Object.entries(leaves(child, name));
        }
        assert.equal(typeof child, 'string', `${name} must be a string`);
        assert.ok(child.trim(), `${name} must not be blank`);
        return [[name, placeholders(child)]];
    }));
}

const channelFiles = [
    'Create.tsx', 'ImportCSV.tsx', 'PastePreviewRow.tsx', 'import-parser.ts',
    'createPayload.ts', 'usePasteImport.ts', 'form/useModelSelection.ts',
].map((file) => `${CHANNEL}/${file}`);

test('channel import UI: channel components never use native select', () => {
    const files = sourceFiles(path.join(ROOT, CHANNEL));
    assert.ok(files.length > 0, 'channel source scan must not be empty');
    for (const file of files) {
        assert.doesNotMatch(fs.readFileSync(file, 'utf8'), /<select\b/, path.relative(ROOT, file));
    }
});

test('channel import UI: design-system baseline has zero debt', () => {
    assert.deepEqual(JSON.parse(read('web/tests/fixtures/design-system-baseline.json')), { entries: {} });
});

test('channel import UI: three locales have identical nonempty keys and per-key placeholders', () => {
    const dictionaries = ['zh_hans', 'zh_hant', 'en'].map((locale) => {
        const source = read(`web/public/locale/${locale}.json`);
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${locale}: UTF-8 BOM`);
        assert.ok(source.split(/\r?\n/).length > 2, `${locale}: keep multiline formatting`);
        const dictionary = leaves(JSON.parse(source).channel.quickImport);
        assert.ok(Object.keys(dictionary).length > 0, `${locale}: quickImport must not be empty`);
        return Object.fromEntries(Object.entries(dictionary).sort(([a], [b]) => a.localeCompare(b)));
    });
    assert.deepEqual(dictionaries[1], dictionaries[0], 'zh_hant keys/placeholders differ');
    assert.deepEqual(dictionaries[2], dictionaries[0], 'en keys/placeholders differ');
});

test('channel import UI: a conflicting paste waits for consent and fills only empty fields', (t) => {
    const runtime = createRuntime();
    const writes = [];
    const types = load('src/api/endpoints/channel/hooks/types.ts');
    const { CreateDialogContent } = load('src/components/modules/channel/Create.tsx', {
        react: runtime.react,
        'next-intl': { useTranslations: () => (key) => key },
        '@/api/endpoints/channel': { ...types, useCreateChannel: () => ({ mutate: (body) => writes.push(body) }) },
        '@/api/endpoints/fingerprint-profile': { useFingerprintProfileList: () => ({ data: [{ id: 27, name: 'Linux · Debian' }] }) },
        '@/api/error-message': {},
        '@/components/common/Toast': { toast: { success() {} } },
        '@/components/ui/button': widgets('Button'),
        '@/components/ui/morphing-dialog': {
            ...widgets('MorphingDialogClose MorphingDialogTitle MorphingDialogDescription'), useMorphingDialog: () => ({}),
        },
        './Form': widgets('ChannelForm'), './ImportCSV': widgets('ChannelImportCSV'),
    });
    const previous = globalThis.requestAnimationFrame;
    globalThis.requestAnimationFrame = (cb) => cb();
    t.after(() => {
        if (previous === undefined) delete globalThis.requestAnimationFrame;
        else globalThis.requestAnimationFrame = previous;
    });
    const render = () => runtime.render(CreateDialogContent);
    const form = () => findElement(render(), (node) => node.type === 'ChannelForm').props;
    const toggle = () => findElement(render(), (node) => node.props['aria-expanded'] !== undefined);
    const scrollers = findAll(render(), (node) => /\boverflow-y-auto\b/.test(node.props.className));
    assert.equal(scrollers.length, 1, 'only the form body scrolls');
    assert.ok(findElement(scrollers[0], (node) => node.type === 'ChannelForm'));
    runtime.runEffects();
    form().onFormDataChange((prev) => ({ ...prev, name: 'manual', cloak_profile_id: 42 }));
    toggle().props.onClick();
    const importer = findElement(render(), (node) => node.type === 'ChannelImportCSV');
    assert.equal(importer.props.debianProfileId, 27);
    importer.props.onPrefillDraft({ name: 'pasted', type: types.ChannelType.OpenAIChat, selectedModels: ['model-x'] });
    assert.equal(toggle().props['aria-expanded'], true);
    assert.deepEqual(form().formData.selected_models, []);
    const prompt = findElement(render(), (node) => node.props.role === 'status');
    findElement(prompt, (node) => node.type === 'Button' && text(node) === 'fillEmpty').props.onClick();
    assert.equal(toggle().props['aria-expanded'], false);
    assert.equal(form().formData.name, 'manual');
    assert.equal(form().formData.cloak_profile_id, 42);
    assert.deepEqual(writes, [], 'prefill alone never creates a channel');
    form().onSubmit({ preventDefault() {} });
    assert.equal(writes.length, 1);
    assert.equal(writes[0].name, 'manual');
    assert.deepEqual(writes[0].selected_models, ['model-x']);
});

test('toolbar opens the current page’s create form without adding a second scroll owner', () => {
    let activeItem;
    const runtime = createRuntime();
    const { Toolbar } = load('src/components/modules/toolbar/index.tsx', {
        react: runtime.react,
        'motion/react': { motion: widgets('div span button'), ...widgets('AnimatePresence') },
        '@/components/ui/morphing-dialog': widgets('MorphingDialog MorphingDialogTrigger MorphingDialogContainer MorphingDialogContent'),
        '@/components/ui/button': { buttonVariants: () => '' },
        '../navbar/nav-store': { useNavStore: () => ({ activeItem }) },
        './search-store': { useSearchStore: (select) => select({ searchTerms: {} }) },
        './view-options-store': { TOOLBAR_PAGES: ['channel', 'model'] },
        './view-menu': widgets('ToolbarViewMenu'),
        '@/components/modules/channel/Create': { CreateDialogContent: 'ChannelForm' },
        '@/components/modules/model/Create': { CreateDialogContent: 'ModelForm' },
    });
    for (const [page, form] of [['channel', 'ChannelForm'], ['model', 'ModelForm']]) {
        activeItem = page;
        const dialog = findElement(runtime.render(Toolbar), (node) => node.type === 'MorphingDialogContent');
        assert.ok(findElement(dialog, (node) => node.type === form));
        assert.match(dialog.props.className, /\boverflow-hidden\b/);
        assert.match(dialog.props.className, /\bmax-h-\S*(?:vh|dvh)/, 'bounded by the viewport');
    }
});

test('channel import UI: quick-paste controls preserve single/batch and uncertainty boundaries', () => {
    const source = read(`${CHANNEL}/ImportCSV.tsx`);
    const row = read(`${CHANNEL}/PastePreviewRow.tsx`);
    assert.match(source, /useState<'paste' \| 'csv'>\('paste'\)/);
    assert.match(source, /const PREVIEW_ROWS = 5/);
    assert.match(source, /paste\.submitSingle\(/, 'single-row action must use the single-row hook');
    assert.match(source, /paste\.submitReadyBatch\(/);
    assert.match(source, /submitBatchCreate/);
    assert.match(source, /submitBatchMixed/);
    assert.match(source, /textChangedSinceParse\s*&&\s*paste\.hasEditedPreview/);
    assert.match(row, /from '@\/components\/ui\/select'/);
    assert.match(row, /maskChannelKey\(activeKey\)/);
    assert.match(row, /nameSource:\s*'explicit'/);
    assert.match(row, /value=\{draft\.baseUrl\}/, 'preview URL must remain editable');
    assert.match(row, /refreshHint/);
    assert.match(row, /onRefresh/);
    assert.match(row, /window\.addEventListener\('blur'/);
    assert.match(row, /visibilitychange/);
    for (const file of [`${CHANNEL}/ImportCSV.tsx`, `${CHANNEL}/PastePreviewRow.tsx`, `${CHANNEL}/Create.tsx`]) {
        assert.doesNotMatch(read(file), /\bstyle\s*=/, `${file}: no inline styles`);
    }
});

test('channel import UI: external discovered_models synchronizes without resetting draft inputs', () => {
    const runtime = createRuntime();
    const { useModelSelection } = load('src/components/modules/channel/form/useModelSelection.ts', {
        react: runtime.react,
        '@/api/endpoints/channel': { useFetchModel: () => ({}) },
        '@/components/common/Toast': {},
        './helpers': {
            recommendedModelsForChannelType: () => [],
            partitionFetchedModelsForChannelType: (_, models) => ({ relevant: models, other: [] }),
        },
    });
    const render = (discovered_models) => runtime.render(useModelSelection, {
        formData: { keys: [], discovered_models }, onFormDataChange: assert.fail,
    });
    const state = render(['original']);
    state.setInputValue('unfinished');
    state.setModelFilter('sonnet');
    const incoming = ['original', 'sonnet[1m]', 'sonnet'];
    render(incoming);
    runtime.runEffects();
    const updated = render(incoming);
    assert.deepEqual(updated.fetchedModels, ['original', 'sonnet']);
    assert.deepEqual(updated.visibleFetchedModels, ['sonnet']);
    assert.equal(updated.inputValue, 'unfinished');
    assert.equal(updated.modelFilter, 'sonnet');
});

test('channel import UI: touched sources stay BOM-free and whitespace-clean', () => {
    const files = [...channelFiles, 'web/src/components/modules/toolbar/index.tsx',
        ...['zh_hans', 'zh_hant', 'en'].map((locale) => `web/public/locale/${locale}.json`)];
    for (const file of files) {
        const source = read(file);
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${file}: UTF-8 BOM`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${file}: trailing whitespace`);
        assert.doesNotMatch(source, /(?:\r?\n){2}$/, `${file}: trailing blank lines`);
    }
});
