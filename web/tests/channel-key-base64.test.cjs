const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const base = 'src/components/modules/channel/';
const b64 = (x) => Buffer.from(x).toString('base64');
const k1 = 'sk-fixture-alpha-123456789', k2 = 'sk-fixture-beta-123456789';
const { inspectKey } = load(base + 'form/key-base64.ts');
test('canonical standard, URL-safe, no padding and explicit wrappers', () => {
    for (const prefix of ['sk-', 'sk-ant-', 'sk-proj-', 'AIza', 'gsk_', 'csk-', 'ghp_']) {
        const key = prefix + 'fixture-alpha-123456';
        for (const encoded of [b64(key), b64(key).replace(/=+$/, ''), 'b64:' + b64(key), 'Bearer ' + b64(key), b64('Bearer ' + key)]) {
            assert.deepEqual(inspectKey(encoded), { kind: 'auto', keys: [key] });
        }
    }
    const urlKey = 'sk-fixture-12345~~~~';
    const url = Buffer.from(urlKey).toString('base64url');
    assert.match(url, /[-_]/);
    assert.deepEqual(inspectKey(url), { kind: 'auto', keys: [urlKey] });
    const opaque = 'opaque-fixture-123456';
    assert.deepEqual(inspectKey('base64:' + b64(opaque)), { kind: 'auto', keys: [opaque] });
    assert.equal(inspectKey(b64(opaque)).kind, 'confirm');
});
test('raw opaque and native credentials, malformed encodings and controls never auto-convert', () => {
    for (const key of [k1, 'AIzaFixture-1234567', 'eyJfixture.eyJtest.signature', 'a.b.c.d.e', 'ya29.fake',
        'Basic ' + b64('user:pass'), b64('fixture:password'), b64(k1 + '\0'), b64(k1 + '\u202e'),
        b64(k1 + '\r\nAuthorization: Basic fake'), b64('sk-xxx'), 'a+/_-aaa99999', b64('not a key'),
        'AAECAwQFBgcICQoL', 'AAAAA', 'abc==xyz', b64('abc'), 'f'.repeat(32), b64(k1).slice(0, 10) + ' ' + b64(k1).slice(10)]) {
        assert.equal(inspectKey(key).kind, 'ignore');
    }
    for (const malformed of ['A', 'Zg=', 'Zm9=', 'Zh==', 'AA=A', 'AA===', '-_+/', '//8=']) {
        assert.deepEqual(inspectKey('b64:' + malformed), { kind: 'blocked', issue: 'invalid' });
    }
    const double = inspectKey(b64(b64(k1)));
    assert.notEqual(double.kind, 'auto');
    assert.ok(!double.keys?.includes(k1));
});
test('only complete safe string arrays or lists convert; unknown or short tokens need a click', () => {
    for (const value of [k1 + '\n' + k2, k1 + '\r\n' + k2, k1 + ',' + k2, JSON.stringify([k1, k2])]) {
        assert.deepEqual(inspectKey(b64(value)), { kind: 'auto', keys: [k1, k2] });
    }
    assert.deepEqual(inspectKey(b64(JSON.stringify([k1]))), { kind: 'auto', keys: [k1] });
    assert.equal(inspectKey(b64('["sk-1","sk-2"]')).kind, 'confirm');
    for (const value of ['[]', '[1,null]', JSON.stringify([k1, 3]), JSON.stringify([k1, 'a b c'])]) {
        assert.notEqual(inspectKey(b64(value)).kind, 'auto');
    }
    assert.equal(inspectKey(b64(Array(1001).fill(k1).join(','))).issue, 'limit');
});
