const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const types = load('src/api/endpoints/channel/hooks/types.ts');
const aliases = load('src/lib/model-aliases.ts');
const mocks = {
    '@/api/endpoints/channel': types,
    '@/api/endpoints/channel/hooks/types': types,
    '@/lib/model-aliases': aliases,
    '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
};
const parser = load('src/components/modules/channel/import-parser.ts', mocks);
const payloads = load('src/components/modules/channel/createPayload.ts', mocks);
const { parseChannelText: parse, resolveDraftTargets: targets, validateDraft: validate } = parser;
const HEADER = 'type,name,baseURL,apiKey,supportedModels,defaultTestModel';
const KEY = 'sk-fixture-alpha-123456789';
const KEY2 = 'sk-fixture-beta-123456789';
const one = (text) => {
    const result = parse(text);
    assert.equal(result.errors.length, 0, JSON.stringify(result.errors));
    assert.equal(result.drafts.length, 1);
    return result.drafts[0];
};
const fixture = (extra = {}) => ({
    id: 'fixture', revision: 0, sourceLines: [1], name: 'Example', nameSource: 'explicit',
    type: 0, protocolInferred: false, baseUrl: 'https://example.com', keys: [KEY],
    probeKeyIndex: 0, selectedModels: ['gpt-4o'], discoveredModels: [], issues: [], ...extra,
});
const existing = (extra = {}) => ({
    id: 42, name: 'Example', type: 0,
    keys: [{ id: 7, enabled: true, channel_key: KEY, remark: '' }], ...extra,
});
const hasError = (draft, field) => validate(draft, [draft], [])
    .some((issue) => issue.level === 'error' && (!field || issue.field === field));

test('RFC4180: BOM, CRLF, case-insensitive header, quoted comma/newline and escaped quote', () => {
    const result = parse('\ufeff' + HEADER.toUpperCase() + '\r\nopenai,"A, ""quoted""\r\nname",https://api.example.com/v1,' + KEY + ',gpt-4o,');
    assert.equal(result.format, 'csv');
    assert.equal(result.errors.length, 0);
    assert.equal(result.drafts[0].name, 'A, "quoted"\nname');
    assert.equal(result.drafts[0].baseUrl, 'https://api.example.com');
});

test('whole markdown fence is removed before format detection', () => {
    assert.equal(one('```json\r\n{"url":"https://example.com","key":"' + KEY + '"}\r\n```').baseUrl, 'https://example.com');
});

test('CSV syntax failures never fall back to free text', () => {
    const result = parse(HEADER + '\nopenai,"unterminated,https://example.com,' + KEY + ',gpt-4o,');
    assert.equal(result.format, 'csv');
    assert.ok(result.errors.length);
    assert.equal(result.drafts.length, 0);
});

test('CSV defaultTestModel must exist and is moved to model-list head', () => {
    const draft = one(HEADER + '\nopenai,A,https://example.com,' + KEY + ',gpt-4o|gpt-4o-mini,gpt-4o-mini');
    assert.deepEqual(draft.selectedModels, ['gpt-4o-mini', 'gpt-4o']);
    const bad = parse(HEADER + '\nopenai,A,https://example.com,' + KEY + ',gpt-4o,missing-model');
    assert.ok(bad.errors.length || bad.drafts.some((row) => hasError(row)));
});

test('type aliases match backend slots and retired type 4 is rejected', () => {
    for (const [name, type] of Object.entries({ openai: 0, deepseek: 0, responses: 1, openai_response: 1,
        anthropic: 2, deepseek_anthropic: 2, gemini: 3, embedding: 5, custom: 6, systemone: 7,
        openai_decisions: 8, decisions: 8, '8': 8, openai_moderation: 9, openai_moderations: 9, moderations: 9, moderation: 9, '9': 9 })) {
        assert.equal(one(JSON.stringify({ type: name, url: 'https://example.com', key: KEY })).type, type);
    }
    assert.equal(one('https://api.example.com/v1/decisions ' + KEY).type, 8);
    assert.equal(one('https://api.example.com/v1/moderations ' + KEY).type, 9);
    const result = parse(JSON.stringify({ type: 4, url: 'https://example.com', key: KEY }));
    assert.ok(result.errors.length || result.drafts.some((draft) => hasError(draft, 'type')));
});

test('malformed JSON and non-object array elements never fall back to text', () => {
    for (const input of ['{"url":"https://example.com",', '["https://example.com", 7]']) {
        const result = parse(input);
        assert.equal(result.format, 'json');
        assert.ok(result.errors.length);
        assert.equal(result.drafts.length, 0);
    }
});

test('JSON field aliases and explicit non-prefixed multi-keys are supported; unknown fields ignored', () => {
    const draft = one(JSON.stringify({ base_url: 'https://example.com/v1', keys: ['opaque-token-a', 'opaque-token-b'],
        supported_models: ['gpt-4o'], name: 'Named', proxy: true, cloak: { profile_id: 99 } }));
    assert.deepEqual(draft.keys, ['opaque-token-a', 'opaque-token-b']);
    assert.equal(draft.nameSource, 'explicit');
    assert.deepEqual(draft.selectedModels, ['gpt-4o']);
    assert.equal(draft.proxy, undefined);
});

test('static curl extracts quoted URL, continuation, headers and JSON body model', () => {
    const draft = one("curl 'https://api.example.com/v1/chat/completions' \\\n  -H 'Authorization: Bearer " + KEY + "' \\\n  --data-raw '{\"model\":\"claude-sonnet-4\",\"messages\":[]}'");
    assert.equal(draft.baseUrl, 'https://api.example.com');
    assert.equal(draft.type, 0);
    assert.deepEqual(draft.keys, [KEY]);
    assert.deepEqual(draft.selectedModels, ['claude-sonnet-4']);
});

test('curl x-api-key/x-goog-api-key support, no @file or variable evaluation', () => {
    assert.equal(one('curl "https://example.com/v1/messages" -H "x-api-key: opaque" -d "{\\\"model\\\":\\\"claude-sonnet-4\\\"}"').type, 2);
    assert.equal(one("curl https://generativelanguage.googleapis.com/v1beta/models -H 'x-goog-api-key: opaque'").type, 3);
    const variable = one("curl https://example.com -H 'Authorization: Bearer $OPENAI_API_KEY' --data @private.json");
    assert.ok(hasError(variable, 'keys'));
    assert.deepEqual(variable.selectedModels, []);
});

test('Chinese labelled block accepts name, explicit key and models', () => {
    const draft = one('名称：中文渠道\n地址：https://example.com/anthropic/v1/messages\n密钥：opaque-token\n模型：claude-sonnet-4\n协议：anthropic');
    assert.equal(draft.name, '中文渠道');
    assert.equal(draft.baseUrl, 'https://example.com/anthropic');
    assert.equal(draft.type, 2);
    assert.equal(draft.protocolInferred, false);
});

test('.env protocol prefixes and quotes are parsed statically', () => {
    const draft = one('ANTHROPIC_BASE_URL="https://example.com/anthropic/v1"\nANTHROPIC_API_KEY="opaque-token"\nMODEL=claude-sonnet-4\nNAME=Env');
    assert.equal(draft.type, 2);
    assert.deepEqual(draft.keys, ['opaque-token']);
    assert.deepEqual(draft.selectedModels, ['claude-sonnet-4']);
});

test('fixed pipe/tab/comma rows support optional model tails', () => {
    for (const separator of ['|', '\t', ',']) {
        const draft = one(['https://example.com/v1', KEY, 'gpt-4o|gpt-4o-mini'].join(separator));
        assert.deepEqual(draft.selectedModels, ['gpt-4o', 'gpt-4o-mini']);
        assert.deepEqual(draft.keys, [KEY]);
    }
});

test('same-block and compatible cross-block keys merge and duplicates are counted exactly', () => {
    const block = one('https://example.com/v1\n' + KEY + '\n' + KEY2);
    assert.deepEqual(block.keys, [KEY, KEY2]);
    const result = parse('https://example.com/v1|' + KEY + '|gpt-4o\n\nhttps://example.com|' + KEY + '|gpt-4o\n\nhttps://example.com|' + KEY2 + '|gpt-4o');
    assert.equal(result.drafts.length, 1);
    assert.deepEqual(result.drafts[0].keys, [KEY, KEY2]);
    assert.equal(result.duplicateKeysRemoved, 1);
});

test('cross-block different model order or conflicting explicit name must remain separate', () => {
    const rows = [{ url: 'https://example.com', key: KEY, models: ['gpt-4o', 'gpt-4o-mini'], name: 'A' },
        { url: 'https://example.com', key: KEY2, models: ['gpt-4o-mini', 'gpt-4o'], name: 'A' },
        { url: 'https://example.com', key: KEY2, models: ['gpt-4o', 'gpt-4o-mini'], name: 'B' }];
    assert.equal(parse(JSON.stringify(rows)).drafts.length, 3);
});

test('free text starts a new row after complete URL+Key; ambiguous URLs error without cartesian keys', () => {
    assert.equal(parse('https://first.example\n' + KEY + '\nhttps://second.example\n' + KEY2).drafts.length, 2);
    const ambiguous = parse('https://first.example https://second.example\n' + KEY);
    assert.ok(ambiguous.errors.length || ambiguous.drafts.some((draft) => hasError(draft)));
    assert.ok(ambiguous.drafts.length < 2);
});

test('claude model name at OpenAI-compatible URL does not infer Anthropic', () => {
    const draft = one('URL=https://openai.example/v1\nKEY=' + KEY + '\nMODEL=claude-opus-4-8');
    assert.equal(draft.type, 0);
    assert.equal(draft.protocolInferred, true);
});

test('explicit type outranks endpoint; endpoint outranks domain; official domains are recognized', () => {
    assert.equal(one(JSON.stringify({ type: 'openai', url: 'https://api.anthropic.com/v1/messages', key: KEY })).type, 0);
    assert.equal(one('https://api.anthropic.com/v1/responses|' + KEY).type, 1);
    assert.equal(one('https://api.anthropic.com|' + KEY).type, 2);
    assert.equal(one('https://generativelanguage.googleapis.com|' + KEY).type, 3);
    for (const [endpoint, type] of [['/v1/embeddings', 5], ['/v1/systemone', 7], ['/v1/chat/completions', 0]]) {
        assert.equal(one('https://example.com' + endpoint + '|' + KEY).type, type);
    }
});

test('custom and SystemOne retain full URL; business prefixes survive normalization', () => {
    for (const type of [6, 7]) {
        assert.equal(one(JSON.stringify({ type, url: 'https://example.com/api/paas/v4/v1', key: KEY })).baseUrl,
            'https://example.com/api/paas/v4/v1');
    }
    assert.equal(one('https://example.com/api/paas/v4/v1/chat/completions|' + KEY).baseUrl, 'https://example.com/api/paas/v4');
});

test('URL must be absolute HTTP(S)', () => {
    for (const url of ['ftp://example.com', '/v1', 'javascript:alert(1)']) {
        const result = parse(JSON.stringify({ url, key: KEY }));
        assert.ok(result.errors.length || result.drafts.some((draft) => hasError(draft, 'baseUrl')));
    }
});

test('generated names suffix existing/batch collisions and never bind existing targets', () => {
    const rows = targets([fixture({ name: 'example.com', nameSource: 'generated' }),
        fixture({ id: 'second', name: 'example.com', nameSource: 'generated' })], [existing({ name: 'example.com' })]);
    assert.deepEqual(rows.map((row) => row.name), ['example.com-2', 'example.com-3']);
    assert.ok(rows.every((row) => row.targetChannelId === undefined));
    assert.deepEqual(targets(rows, [existing({ name: 'example.com' })]).map((row) => row.name), rows.map((row) => row.name));
});

test('only explicit unique existing name binds; ambiguous old names remain errors', () => {
    assert.equal(targets([fixture({ name: ' example ' })], [existing()])[0].targetChannelId, 42);
    const rows = targets([fixture()], [existing(), existing({ id: 43, name: 'EXAMPLE' })]);
    assert.equal(rows[0].targetChannelId, undefined);
    assert.ok(validate(rows[0], rows, [existing(), existing({ id: 43, name: 'EXAMPLE' })]).some((issue) => issue.level === 'error'));
});

test('placeholders block submission and Bearer is only stripped as a prefix', () => {
    for (const key of ['${OPENAI_API_KEY}', '$OPENAI_API_KEY', '<your-key>', 'sk-xxx', '...', 'Bearer']) {
        const result = parse(JSON.stringify({ url: 'https://example.com', key }));
        assert.ok(result.errors.length || result.drafts.some((draft) => hasError(draft, 'keys')));
    }
    assert.deepEqual(one('URL=https://example.com\nKEY=Bearer opaque-token').keys, ['opaque-token']);
});

test('bare long English prose is never a key; headers, v1, date and Chinese prose never become models', () => {
    const noKey = parse('https://example.com\nThisIsAnArbitraryLongEnglishWordWithoutAKeyPrefix');
    assert.ok(noKey.errors.length || !noKey.drafts.length || noKey.drafts.some((draft) => hasError(draft, 'keys')));
    const draft = one('https://example.com\n' + KEY + '\nAuthorization: Bearer\nContent-Type: application/json\nanthropic-version: 2023-06-01\nv1\n这是接口说明\n/v1/chat/completions');
    assert.deepEqual(draft.selectedModels, []);
});

test('model commas are errors; 1m aliases are cleaned without losing context flag', () => {
    assert.ok(hasError(one(JSON.stringify({ url: 'https://example.com', key: KEY, models: ['bad,model'] })), 'selectedModels'));
    const draft = one(JSON.stringify({ type: 2, url: 'https://example.com', key: KEY, models: ['opus[1m]'] }));
    assert.deepEqual(draft.selectedModels, ['claude-opus-4-8']);
    assert.equal(payloads.buildCreatePayloadFromDraft(draft, 31).anthropic_context_1m, true);
});

test('input limits reject >1MiB UTF-8 and >1000 records, never truncate silently', () => {
    const tooLarge = parse('中'.repeat(350000));
    assert.ok(tooLarge.errors.length);
    assert.equal(tooLarge.drafts.length, 0);
    const tooMany = parse(JSON.stringify(Array.from({ length: 1001 }, (_, i) => ({ url: 'https://example.com/' + i, key: KEY }))));
    assert.ok(tooMany.errors.length);
    assert.equal(tooMany.drafts.length, 0);
});

test('record limit counts records rather than pretty-printed JSON physical lines', () => {
    const rows = Array.from({ length: 200 }, (_, i) => ({ url: 'https://example.com/' + i, key: KEY }));
    const result = parse(JSON.stringify(rows, null, 2));
    assert.equal(result.errors.length, 0);
    assert.equal(result.drafts.length, 200);
});

test('ambiguous labels and keys in model columns are rejected without exposing secrets', () => {
    assert.ok(parse('地址：https://a.example\n地址：https://b.example\n密钥：' + KEY).errors.length);
    const draft = one('https://example.com|' + KEY + '|gpt-4o|' + KEY2);
    assert.ok(hasError(draft, 'selectedModels'));
    assert.ok(!draft.selectedModels.includes(KEY2));
    const malformed = parse('{"key":"' + KEY + '",');
    assert.ok(malformed.errors.every((error) => !error.message.includes(KEY)));
});

test('key dedupe trims exact values (case-sensitive), and masking never reveals a short key', () => {
    assert.deepEqual(parser.dedupeKeys([' A ', 'A', 'a', '', '  ']), { keys: ['A', 'a'], removed: 1 });
    assert.notEqual(parser.maskChannelKey('short'), 'short');
    assert.ok(!parser.maskChannelKey(KEY).includes(KEY));
    assert.equal(parser.normalizeChannelNameKey(' EXAMPLE '), 'example');
});

test('initial/create payload retains Debian fingerprint, mapping, capabilities and all request defaults', () => {
    const form = payloads.createInitialChannelFormData(31);
    assert.equal(form.cloak_profile_id, 31);
    assert.equal(form.race_key_concurrency, 2);
    assert.equal(form.probe_enabled, false);
    form.model_mapping = { public: 'upstream' };
    form.capabilities = ['embeddings'];
    form.base_urls = [{ url: 'https://example.com/v1/chat/completions', delay: 8 }];
    const body = payloads.buildCreateChannelPayload(form);
    assert.deepEqual(body.cloak, { mode: 'auto', profile_id: 31, shape: '' });
    assert.deepEqual(body.model_mapping, { public: 'upstream' });
    assert.deepEqual(body.capabilities, ['embeddings']);
    assert.deepEqual(body.base_urls, [{ url: 'https://example.com', delay: 8 }]);
    assert.equal(body.queue_size, 0);
    assert.equal(body.probe_daily_cap, 0);
    assert.equal(payloads.buildCreatePayloadFromDraft(fixture(), 31).cloak.profile_id, 31);
});

test('key append payload contains only key diff; duplicate-only update is no-op', () => {
    const update = payloads.buildKeyUpdatePayload(existing(), fixture({ keys: [' ' + KEY + ' ', KEY2, KEY2] }), false);
    assert.deepEqual(Object.keys(update.payload).sort(), ['expected_revision', 'id', 'keys_to_add']);
    assert.deepEqual(update.payload.keys_to_add, [{ enabled: true, channel_key: KEY2, remark: 'Clipboard import' }]);
    assert.equal(update.addedCount, 1);
    assert.equal(update.deletedCount, 0);
    assert.equal(update.skippedDuplicates, 2);
    const skipped = payloads.buildKeyUpdatePayload(existing(), fixture(), false);
    assert.deepEqual(skipped.payload, { id: 42, expected_revision: 0 });
    assert.equal(skipped.addedCount, 0);
});

test('key replacement deletes only persisted ids and adds every unique valid draft key', () => {
    const update = payloads.buildKeyUpdatePayload(existing({ keys: [...existing().keys, { id: 0, channel_key: 'unsaved' }] }), fixture({ keys: [KEY, KEY2, KEY] }), true);
    assert.deepEqual(Object.keys(update.payload).sort(), ['expected_revision', 'id', 'keys_to_add', 'keys_to_delete']);
    assert.deepEqual(update.payload.keys_to_delete, [7]);
    assert.deepEqual(update.payload.keys_to_add.map((key) => key.channel_key), [KEY, KEY2]);
    assert.equal(update.deletedCount, 1);
    assert.throws(() => payloads.buildKeyUpdatePayload(existing(), fixture({ keys: ['sk-xxx'] }), true));
});

test('single-row prefill preserves advanced form fields and merges discovered candidates', () => {
    const prev = { ...payloads.createInitialChannelFormData(31), proxy: true, rpm_limit: 77,
        custom_header: [{ header_key: 'X-Test', header_value: 'yes' }], model_mapping: { a: 'b' },
        channel_proxy: 'socks5://localhost:9000', param_override: '{"temperature":0.2}', discovered_models: ['old'] };
    const next = payloads.mergeDraftIntoFormData(prev, fixture({ discoveredModels: ['new', 'old'] }));
    for (const field of ['cloak_profile_id', 'proxy', 'rpm_limit', 'custom_header', 'model_mapping', 'channel_proxy', 'param_override']) {
        assert.deepEqual(next[field], prev[field], field);
    }
    assert.deepEqual(next.discovered_models, ['old', 'new']);
    assert.deepEqual(next.selected_models, ['gpt-4o']);
    assert.equal(prev.name, '');
});

test('empty draft models never clear existing model/custom_model/selection; conflict opt-out preserves edited values', () => {
    const prev = { ...payloads.createInitialChannelFormData(31), name: 'User edit', selected_models: ['old'],
        model: 'old', custom_model: 'custom', base_urls: [{ url: 'https://user.example', delay: 9 }],
        keys: [{ enabled: false, channel_key: 'user-key', remark: 'keep' }] };
    const draft = fixture({ selectedModels: [] });
    assert.equal(payloads.hasFormPrefillConflicts(prev, draft), true);
    const next = payloads.mergeDraftIntoFormData(prev, draft);
    assert.deepEqual(next.selected_models, ['old']);
    assert.equal(next.model, 'old');
    assert.equal(next.custom_model, 'custom');
    const keep = payloads.mergeDraftIntoFormData(prev, draft, false);
    assert.equal(keep.name, prev.name);
    assert.deepEqual(keep.base_urls, prev.base_urls);
    assert.deepEqual(keep.keys, prev.keys);
});

test('clipboard source files satisfy physical-line, UTF-8 BOM and whitespace budgets', () => {
    const files = [['src/components/modules/channel/import-parser.ts', 450], ['src/components/modules/channel/import-parser-formats.ts', 450],
        ['src/components/modules/channel/createPayload.ts', 250],
        ['src/components/modules/channel/usePasteImport.ts', 450], ['tests/channel-import-parser.test.cjs', 400]];
    for (const [file, max] of files) {
        const source = readFileSync(path.resolve(__dirname, '..', file), 'utf8');
        assert.notEqual(source.charCodeAt(0), 0xfeff, file);
        assert.ok(source.trimEnd().split('\n').length <= max, file);
        assert.doesNotMatch(source, /[\t ]+$/m, file);
        assert.doesNotMatch(source, /\n\s*\n$/, file);
    }
});
