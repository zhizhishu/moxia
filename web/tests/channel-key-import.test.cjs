const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const base = 'src/components/modules/channel/';
const b64 = (x) => Buffer.from(x).toString('base64');
const k1 = 'sk-fixture-alpha-123456789', k2 = 'sk-fixture-beta-123456789';
const { parseKeyInput } = load(base + 'form/key-import.ts');
const { inspectKey } = load(base + 'form/key-base64.ts');
const aliases = load('src/lib/model-aliases.ts'), types = load('src/api/endpoints/channel/hooks/types.ts');
const { parseChannelText } = load(base + 'import-parser.ts', {
    '@/api/endpoints/channel': types, '@/api/endpoints/channel/hooks/types': types, '@/lib/model-aliases': aliases,
    '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
});
test('mixed sources and decoded duplicates remain ordered; single JSON element unwraps', () => {
    assert.deepEqual(parseKeyInput([k1, b64(k2), b64(k1)].join('\r\n')), { keys: [k1, k2], decoded: 2, removed: 1 });
    assert.deepEqual(parseKeyInput(JSON.stringify([b64(k1)])).keys, [k1]);
    for (const x of ['[]', '[1]', '[null,"ok"]', '{}', '{oops']) assert.equal(parseKeyInput(x).issue, 'invalid');
    assert.equal(parseKeyInput('a'.repeat(1024 * 1024 + 1)).issue, 'limit');
    assert.deepEqual(parseKeyInput(k1 + '\n' + b64(Array(1000).fill(k2).join(','))).keys, []);
});
test('Vertex raw/encoded/embedded credentials are isolated; never expose private details in errors', () => {
    const fake = { type: 'service_account', project_id: 'fixture', client_email: 'fixture@example.invalid',
        private_key: '-----BEGIN PRIVATE KEY-----\nSYNTHETIC-NOT-PEM\n-----END PRIVATE KEY-----' };
    for (const [value, issue] of [[fake, 'credential'], [{ ...fake, project_id: '' }, 'incompleteCredential'],
        [{ ...fake, token_uri: 'https://example.invalid/token' }, 'untrustedCredential']]) {
        const raw = JSON.stringify(value, null, 2);
        for (const input of [raw, b64(raw), 'b64:' + b64(raw)]) {
            assert.deepEqual(inspectKey(input), { kind: 'blocked', issue });
            assert.deepEqual(parseKeyInput(input).keys, []);
        }
        const result = parseChannelText(JSON.stringify({ url: 'https://example.invalid', key: b64(raw) }));
        assert.equal(result.drafts.length, 0);
        assert.ok(result.errors.length);
        assert.ok(!JSON.stringify(result.errors).includes('SYNTHETIC'));
    }
});
test('quick import transforms only the key field, skips Basic and opaque non-key metadata', () => {
    const url = 'https://example.invalid', encoded = b64(k1);
    const cases = [JSON.stringify({ url, key: encoded, models: [encoded] }), url + '|' + encoded + '|' + encoded,
        'URL=' + url + '\nKEY=' + encoded + '\nMODELS=' + encoded,
        'curl ' + url + " -H 'Authorization: Bearer " + encoded + "' --data '" + JSON.stringify({ model: encoded }) + "'",
        'type,name,baseURL,apiKey,supportedModels,defaultTestModel\nopenai,Fixture,' + url + ',' + encoded + ',' + encoded + ','];
    for (const input of cases) {
        const result = parseChannelText(input);
        assert.deepEqual(result.errors, []);
        const [row] = result.drafts;
        assert.deepEqual(row.keys, [k1]);
        assert.deepEqual(row.originalKeys, [encoded]);
        assert.deepEqual(row.selectedModels, [encoded]);
    }
    assert.deepEqual(parseChannelText(url + '\n' + encoded).drafts[0].keys, [k1]);
    assert.deepEqual(parseChannelText('curl ' + url + " -H 'Authorization: Basic " + encoded + "'").drafts[0].keys, []);
});
