// Run from web/: node --test tests/channel-import-ui-guard.test.cjs
// Static guardrails plus the form's model selection hook; no network or browser.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { warnIfLong } = require('./source-size.cjs');
const { load } = require('./load-typescript.cjs');
const { createRuntime } = require('./hlwy-harness.cjs');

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

const boundedFiles = [
    [`${CHANNEL}/Create.tsx`, 260],
    [`${CHANNEL}/ImportCSV.tsx`, 400],
    [`${CHANNEL}/PastePreviewRow.tsx`, 350],
    [`${CHANNEL}/import-parser.ts`, 500],
    [`${CHANNEL}/createPayload.ts`, 500],
    [`${CHANNEL}/usePasteImport.ts`, 500],
    [`${CHANNEL}/form/useModelSelection.ts`, 160],
    ['web/src/components/modules/toolbar/index.tsx', 360],
];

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

test('channel import UI: report sources above the suggested sizes', (t) => {
    for (const [file, cap] of boundedFiles) warnIfLong(t, file, read(file), cap);
});

test('channel import UI: create prefill and WebKit single-scroll body stay connected', () => {
    const create = read(`${CHANNEL}/Create.tsx`);
    assert.match(create, /<ChannelImportCSV\b[^>]*onPrefillDraft=\{handlePrefillDraft\}/);
    assert.match(create, /<ChannelImportCSV\b[^>]*debianProfileId=\{debianProfileId\}/);
    assert.match(create, /flex-auto min-h-0 overflow-y-auto px-4 pb-6 md:px-6/);
    assert.match(create, /shrink-0 px-4 pt-4 md:px-6 md:pt-5/);
    for (const helper of ['createInitialChannelFormData', 'buildCreateChannelPayload', 'hasFormPrefillConflicts', 'mergeDraftIntoFormData']) {
        assert.match(create, new RegExp(`\\b${helper}\\s*\\(`), `${helper} must be called`);
    }
    assert.match(create, /import\s*\{[^}]*createInitialChannelFormData[^}]*\}\s*from '\.\/createPayload'/);
    assert.doesNotMatch(create, /\b(?:h-full|flex-1)\b/, 'avoid a fragile middle height chain');
    const toolbar = read('web/src/components/modules/toolbar/index.tsx');
    assert.match(toolbar, /toolbarItem === 'channel'\s*\?\s*'flex h-\[calc\(100dvh-2rem\)\]/);
    assert.match(toolbar, /h-\[calc\(100dvh-2rem\)\] max-h-\[calc\(100dvh-2rem\)\] sm:h-fit sm:max-h-\[calc\(100dvh-3rem\)\] p-0 sm:p-0/);
    const unchangedDialog = 'flex max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-4xl flex-col overflow-hidden rounded-3xl bg-card px-4 py-4 text-card-foreground shadow-sm md:w-fit md:max-w-[calc(100vw-2rem)] md:px-6';
    assert.ok(toolbar.includes(`: '${unchangedDialog}'`), 'non-channel dialog styles must stay unchanged');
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
    const files = [...boundedFiles.map(([file]) => file),
        ...['zh_hans', 'zh_hant', 'en'].map((locale) => `web/public/locale/${locale}.json`)];
    for (const file of files) {
        const source = read(file);
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${file}: UTF-8 BOM`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${file}: trailing whitespace`);
        assert.doesNotMatch(source, /(?:\r?\n){2}$/, `${file}: trailing blank lines`);
    }
});
