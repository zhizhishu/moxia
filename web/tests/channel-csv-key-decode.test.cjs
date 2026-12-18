const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const base = 'src/components/modules/channel/';
const b64 = (x) => Buffer.from(x).toString('base64');
const k1 = 'sk-fixture-alpha-123456789', k2 = 'sk-fixture-beta-123456789';
const { preprocessCSV, scanCsv, prepareCSVFile } = load(base + 'form/csv-key-preprocess.ts');
const header = 'type,name,baseURL,apiKey,supportedModels,defaultTestModel';
const row = (key) => header + '\r\nopenai,"one, ""two""\r\nthree",https://example.invalid,' + key + ',' + b64(k1) + ',';
test('RFC4180 quote, comma, newline and embedded quote survive reserialization; only fourth column changes', () => {
    const input = '\ufeff' + row(b64(k2));
    const prepared = preprocessCSV(input);
    assert.equal(prepared.count, 1);
    const wanted = scanCsv(input.slice(1)).records.map((r) => r.fields);
    wanted[1][3] = k2;
    assert.deepEqual(scanCsv(prepared.text).records.map((r) => r.fields), wanted);
    assert.equal(preprocessCSV(row(k2)).text, undefined);
});
test('multi-key cells cannot become same-name rows; malformed CSV, large file and invalid UTF-8 stop before upload', async () => {
    for (const key of [b64(k1 + '\n' + k2), b64(JSON.stringify([k1, k2])), '"' + k1 + ',' + k2 + '"']) {
        assert.deepEqual(preprocessCSV(row(key)), { error: 'csvMulti' });
    }
    assert.equal(preprocessCSV(row('"broken')).error, 'csvInvalid');
    assert.equal(preprocessCSV('not-a-header').error, 'csvInvalid');
    assert.equal(preprocessCSV(row('b64:bad??')).error, 'invalid');
    assert.equal(preprocessCSV(row('a'.repeat(1024 * 1024))).error, 'limit');
    assert.equal((await prepareCSVFile({ size: 1, arrayBuffer: async () => Uint8Array.of(255).buffer })).error, 'csvInvalid');
});
