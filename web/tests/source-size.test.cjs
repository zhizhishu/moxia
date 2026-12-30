const { test } = require('node:test');
const assert = require('node:assert/strict');
const { warnIfLong } = require('./source-size.cjs');

test('physical-line guidance is silent at the limit and only diagnoses excess lines', () => {
    const messages = [];
    const reporter = { diagnostic: (message) => messages.push(message) };
    const atLimit = 'line\r\n'.repeat(500);
    warnIfLong(reporter, 'edge.ts', atLimit);
    assert.equal(messages.length, 0);
    warnIfLong(reporter, 'new.ts', atLimit + 'last');
    assert.equal(messages.length, 1);
    assert.ok(messages[0].includes('new.ts') && messages[0].includes('501'));
    warnIfLong(reporter, 'short.ts', 'one\ntwo\n', 1);
    assert.equal(messages.length, 2);
});
