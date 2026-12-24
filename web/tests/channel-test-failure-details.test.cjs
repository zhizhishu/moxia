'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { draft, formHarness, savedChannel, dialogHarness, find, text } = require('./channel-test-harness.test.cjs');

const unknown = 'log.mediaTasks.statusUnknown';
const transport = 'modelAudit.fingerprint.detail.reason.transport';
const noResult = 'channel.form.testNoResult';
const gateway = 'liveRouting.timingGateway';
const fixture = {
    keys: [{ enabled: true, channel_key: 'opaque-fixture-value' }],
    base_urls: [{ url: 'https://configured-unit.example/v1', delay: 0 }],
};
const failure = {
    success: false, status_code: 403,
    error: 'policy denied for opaque-fixture-value at https://unit.invalid/a?token=fake',
    attempts: [
        { status: 'failed', attempt_num: 1, msg: 'first rule declined on CONFIGURED-UNIT.EXAMPLE token=synthetic; Basic U0FNUExF; [2001:db8::1]:443', proxy_target: 'private-proxy-target' },
        { status: 'failed', attempt_num: 2, msg: 'policy denied for opaque-fixture-value at https://unit.invalid/a?token=fake' },
        { status: 'success', attempt_num: 3, msg: 'irrelevant-success-detail' },
    ],
    response_preview: 'failure-body-not-for-display',
};
const forbidden = /opaque-fixture-value|unit\.invalid|configured-unit\.example|synthetic|U0FNUExF|2001:db8|private-proxy-target|failure-body-not-for-display|irrelevant-success-detail/i;

function openInline() {
    const h = formHarness(draft(fixture));
    h.props.channelId = 1;
    h.render();
    assert.equal(h.button().props.disabled, false, 'the saved-channel button is reachable');
    h.button().props.onClick();
    return { h, callbacks: h.writes[0].callbacks };
}

test('saved-channel form shows returned HTTP status, redacted reason and distinct failed attempt, including in its toast', () => {
    const { h, callbacks } = openInline();
    callbacks.onSuccess({ results: [failure] });
    h.render();
    const desc = h.toasts.at(-1).options.description;
    assert.ok(text(h.tree()).includes(desc));
    assert.match(desc, /^HTTP 403 · policy denied/);
    assert.match(desc, /\n#1 · first rule declined/);
    assert.equal((desc.match(/policy denied/g) || []).length, 1);
    assert.doesNotMatch(desc, forbidden);
});

test('form never fabricates upstream HTTP from a proxy field, an attempt or an error body', () => {
    const { h, callbacks } = openInline();
    callbacks.onSuccess({ results: [{
        success: false, status_code: 503, proxy_status: 403, error: 'gateway unavailable',
        attempts: [{ status: 'failed', attempt_num: 1, msg: 'rule #403 refused' }],
    }] });
    h.render();
    assert.match(text(h.tree()), /HTTP 503 · gateway unavailable/);
    assert.match(text(h.tree()), /#1 · rule #403 refused/);
    assert.doesNotMatch(h.toasts.at(-1).options.description, /HTTP 403|upstream 403/i);
});

test('explicit zero, unreported/malformed status, attempt-only failure and absent result remain distinct', () => {
    const { h, callbacks } = openInline();
    for (const [row, expected, absent] of [
        [{ status_code: 0, error: 'no reply' }, transport, unknown],
        [{ error: 'send request: Post "https://unit.invalid/test": dial tcp: connection refused' }, transport, unknown],
        [{ error: 'timeout' }, unknown, transport],
        [{ error: 'unknown cause' }, unknown, transport],
        [{ status_code: '403', attempts: [{ status: 'failed', attempt_num: 2, msg: 'not permitted' }] }, '#2 · not permitted', 'HTTP 403'],
        [null, noResult, transport],
    ]) {
        callbacks.onSuccess({ results: row ? [{ ...row, success: false }] : [] });
        h.render();
        const desc = h.toasts.at(-1).options.description;
        assert.ok(desc.includes(expected));
        assert.ok(!desc.includes(absent));
        assert.ok(text(h.tree()).includes(desc));
        assert.doesNotMatch(desc, /HTTP 0\b/);
    }
});

test('gateway HTTP error, browser fetch rejection and an unclassified exception are not interchangeable', () => {
    const { h, callbacks } = openInline();
    const error = Object.assign(new Error('gateway unavailable; token=synthetic'), { name: 'ApiRequestError', code: 503 });
    for (const [input, status] of [[error, 'HTTP 503'], [new TypeError('Failed to fetch'), transport], [new SyntaxError('invalid response'), unknown]]) {
        callbacks.onError(input);
        h.render();
        const desc = h.toasts.at(-1).options.description;
        assert.ok(desc.includes(gateway));
        assert.ok(desc.includes(status));
        assert.ok(text(h.tree()).includes(desc));
        assert.doesNotMatch(desc, /synthetic|HTTP 403|upstream/i);
    }
});

test('saved-channel dialog single row and repeated summary expose the same safe failure evidence, including hover', async () => {
    for (const repeat of [1, 2]) {
        const h = dialogHarness(savedChannel(fixture));
        h.respond(async () => ({ results: [failure] }));
        h.render();
        if (repeat !== 1) { h.repeatInput().props.onChange({ target: { value: String(repeat) } }); h.render(); }
        await h.run().props.onClick();
        h.render();
        const nodes = find(h.tree(), (n) => typeof n.props.title === 'string' && n.props.title.includes('policy denied'));
        assert.ok(nodes.length, 'hover text comes from the redacted result or representative summary');
        for (const n of nodes) {
            assert.match(n.props.title, /HTTP 403 · policy denied/);
            assert.match(n.props.title, /#1 · first rule declined/);
            assert.ok(text(n).includes(n.props.title));
            assert.doesNotMatch(text(n) + n.props.title, forbidden);
        }
        assert.equal(h.writes.length, repeat);
    }
});

test('status, gateway and transport labels resolve distinctly in each shipped locale', () => {
    for (const name of ['en', 'zh_hans', 'zh_hant']) {
        const locale = require('../public/locale/' + name + '.json');
        const labels = [unknown, transport, noResult, gateway].map((key) => key.split('.').reduce((value, part) => value[part], locale));
        for (const label of labels) assert.ok(typeof label === 'string' && label.trim());
        assert.equal(new Set(labels).size, labels.length);
    }
});
